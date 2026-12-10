/**
 * FreeHand-on-Pi
 *
 * Rebuilds microsoft/FreeHand's four decisions on top of Pi:
 *
 *   strategy    the ~200-word prompt in .pi/freehand/prompt.md replaces Pi's system prompt
 *   execution   `bash` is the only tool, with FreeHand's timeout and truncation
 *   memory      the model edits its own transcript file; the extension sends that version
 *   compaction  disabled in .pi/settings.json, last-resort summarize kept
 *
 * The memory loop follows FreeHand's runtime/agent.py rather than Pi's context_edit entries:
 *
 *   1. `context`, fired before every request, sends the transcript the model last wrote and
 *      appends anything new (the user's prompt) that is not in it yet.
 *   2. During a turn the model may edit the file with bash; at `turn_end` the edit is adopted
 *      (this turn's assistant message and tool results are the tail that follows it).
 *   3. `turn_end` then writes the file again, with the turn's messages and the meter line.
 *   4. If the provider rejects the edited transcript, `agent_before_settle` restores the last
 *      accepted version, tells the model, and asks for one more request.
 *   5. The meter line reports the tokens of the last request; right after an adopted edit it reports
 *      FreeHand's size-scaled estimate of the edited transcript (agent.py:409, 1044-1046) instead,
 *      because Pi's own context number measures Pi's session, which no edit of ours changes.
 *
 * Pi's session log is never edited, so resume, `/tree` and `/fork` keep working; the file is
 * a working copy and, as in FreeHand, the only thing the model's edits change.
 */

import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, extname, isAbsolute, join, resolve } from "node:path";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

type AnyRecord = Record<string, any>;

interface Totals {
	input: number;
	cacheRead: number;
	output: number;
	cost: number;
}

interface BoundaryDraft {
	type: "context_edit";
	targetId: string;
	replacement: { content: unknown } | null;
}

const PROMPT_RELATIVE_PATH = join(".pi", "freehand", "prompt.md");
const CONFIG_RELATIVE_PATH = join(".pi", "freehand", "config.json");
const TRANSCRIPT_NAME = "freehand-transcript.jsonl";
const NOTE_TYPE = "freehand-note";
const METER_TYPE = "freehand-meter";
const ADDED_TYPE = "freehand-context";
const IMAGE_TYPES: Record<string, string> = {
	".png": "image/png",
	".jpg": "image/jpeg",
	".jpeg": "image/jpeg",
	".gif": "image/gif",
	".webp": "image/webp",
};
const IMAGE_PART_TYPES = new Set(["image", "input_image", "image_url"]);
// FreeHand's per-image figure for its estimate ("not billed, not sent") — agent.py:387.
const IMAGE_TOKENS_EST = 1500;
const ZERO_USAGE = {
	input: 0,
	output: 0,
	cacheRead: 0,
	cacheWrite: 0,
	totalTokens: 0,
	cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
};

/** Key-order-independent serialization, so reformatting an entry is not a change. */
function stable(value: unknown): string {
	if (value === undefined) return "undefined";
	if (value === null || typeof value !== "object") return JSON.stringify(value) ?? "null";
	if (Array.isArray(value)) return `[${value.map(stable).join(",")}]`;
	const record = value as Record<string, unknown>;
	const keys = Object.keys(record).sort();
	return `{${keys.map((key) => `${JSON.stringify(key)}:${stable(record[key])}`).join(",")}}`;
}

function sha(text: string): string {
	return createHash("sha256").update(text).digest("hex");
}

function normalizeContent(role: string | undefined, content: unknown): unknown {
	if ((role === "assistant" || role === "toolResult") && typeof content === "string") {
		return [{ type: "text", text: content }];
	}
	return content;
}
/** (JSON characters with image data left out, number of images) of transcript items. An image is
 *  hundreds of KB of base64 but only a thousand or two tokens, so an estimate scaled by size must
 *  leave the image data out — FreeHand's text_size() (agent.py:390). */
function textSize(value: unknown): { chars: number; images: number } {
	let images = 0;
	const strip = (node: unknown): unknown => {
		if (Array.isArray(node)) return node.map(strip);
		if (node && typeof node === "object") {
			const record = node as AnyRecord;
			const type = record.type;
			if (typeof type === "string" && IMAGE_PART_TYPES.has(type)) {
				images++;
				return { type };
			}
			const out: AnyRecord = {};
			for (const [key, item] of Object.entries(record)) out[key] = strip(item);
			return out;
		}
		return node;
	};
	return { chars: JSON.stringify(strip(value)).length, images };
}

/** The context after an edit, from the context before it (*t0* tokens): text scaled by its size,
 *  images counted. FreeHand's estimate_tokens() (agent.py:409). Null when there is nothing to
 *  scale from, which leaves the last real measurement in place. */
function estimateTokens(t0: number | null, before: unknown, after: unknown): number | null {
	const b = textSize(before);
	const a = textSize(after);
	if (!t0 || !b.chars) return null;
	const text = Math.max(t0 - b.images * IMAGE_TOKENS_EST, 0);
	return Math.round(text * (a.chars / b.chars) + a.images * IMAGE_TOKENS_EST);
}

function percentChange(before: number, after: number): string {
	if (!before) return "0%";
	const percent = Math.round((after / before - 1) * 100);
	return `${percent > 0 ? "+" : ""}${percent}%`;
}

export default function freehand(pi: ExtensionAPI) {
	let startedAt = Date.now();
	let totals: Totals = { input: 0, cacheRead: 0, output: 0, cost: 0 };

	// The transcript the model edits and the extension tracks.
	let items: AnyRecord[] = [];
	let ids: string[] = [];
	let poolLen = 0;
	let writtenCount = 0;
	let writtenHash = "";
	let editedPending = false;
	let lastGood: AnyRecord[] | null = null;
	let extraSinceGood: AnyRecord[] = [];
	let nextId = 1;
	let compacting = false;
	let resetFromBranch = false;
	// FreeHand's two sources for the number in the meter: the last request's real input tokens, and
	// the estimate that replaces it after an edit until the next request reports real usage again.
	let lastContextTokens: number | null = null;
	let contextEst: number | null = null;

	const promptPath = (ctx: ExtensionContext) => join(ctx.cwd, PROMPT_RELATIVE_PATH);
	const active = (ctx: ExtensionContext) => existsSync(promptPath(ctx));

	const transcriptPath = (ctx: ExtensionContext) => {
		const file = ctx.sessionManager.getSessionFile();
		return file
			? join(dirname(file), `${basename(file).replace(/\.jsonl$/, "")}.${TRANSCRIPT_NAME}`)
			: join(tmpdir(), "freehand-pi", `${process.pid}-${TRANSCRIPT_NAME}`);
	};

	const newId = () => `m${nextId++}`;

	function config(ctx: ExtensionContext): AnyRecord {
		try {
			return JSON.parse(readFileSync(join(ctx.cwd, CONFIG_RELATIVE_PATH), "utf-8")) as AnyRecord;
		} catch {
			return {};
		}
	}

	function reset(): void {
		items = [];
		ids = [];
		poolLen = 0;
		writtenCount = 0;
		writtenHash = "";
		editedPending = false;
		lastGood = null;
		extraSinceGood = [];
		nextId = 1;
		compacting = false;
		resetFromBranch = false;
		lastContextTokens = null;
		contextEst = null;
	}

	/** One transcript line: the entry's id, role and content, plus what a rewrite must keep. */
	function lineFor(message: AnyRecord, id: string): AnyRecord {
		const line: AnyRecord = { id, role: message.role, content: message.content };
		if (message.role === "custom") line.customType = message.customType;
		if (message.role === "toolResult") {
			line.toolCallId = message.toolCallId;
			line.toolName = message.toolName;
			line.isError = Boolean(message.isError);
		}
		return line;
	}

	function writeTranscript(ctx: ExtensionContext): void {
		const path = transcriptPath(ctx);
		// Adopted lines keep the ids they were written with; after a resume those can collide with
		// the fresh counter, so every id is made unique before it is used again.
		const seen = new Set<string>();
		for (let i = 0; i < items.length; i++) {
			if (!ids[i] || seen.has(ids[i])) ids[i] = newId();
			seen.add(ids[i]);
		}
		const text = items.map((message, i) => JSON.stringify(lineFor(message, ids[i]))).join("\n") + "\n";
		try {
			mkdirSync(dirname(path), { recursive: true });
			writeFileSync(`${path}.tmp`, text);
			renameSync(`${path}.tmp`, path);
			writtenHash = sha(text);
			writtenCount = items.length;
		} catch {
			// A transcript that cannot be written is a harness problem, not the model's.
		}
	}

	function note(text: string): void {
		items.push({
			role: "custom",
			customType: NOTE_TYPE,
			content: text,
			display: true,
			timestamp: Date.now(),
		});
		ids.push(newId());
	}

	/** A transcript line the model added: its content, with image paths replaced by image data. */
	function addedMessage(line: AnyRecord, ctx: ExtensionContext): AnyRecord | undefined {
		let content = line.content;
		if (content === undefined && (line.type === "image" || line.type === "text")) content = [line];
		if (typeof content !== "string" && !Array.isArray(content)) return undefined;
		if (Array.isArray(content)) {
			const parts: AnyRecord[] = [];
			for (const part of content) {
				if (part?.type === "image" && typeof part.path === "string" && !part.data) {
					const file = isAbsolute(part.path) ? part.path : resolve(ctx.cwd, part.path);
					try {
						parts.push({
							type: "image",
							data: readFileSync(file).toString("base64"),
							mimeType: IMAGE_TYPES[extname(file).toLowerCase()] ?? "image/png",
						});
					} catch {
						note(`[harness] could not read the image ${part.path}; that line was left out.`);
					}
				} else {
					parts.push(part);
				}
			}
			content = parts;
		}
		const role = line.role === "user" || line.role === "assistant" || line.role === "toolResult" ? line.role : "custom";
		if (role === "custom") {
			return {
				role: "custom",
				customType: line.customType ?? ADDED_TYPE,
				content,
				display: true,
				timestamp: Date.now(),
			};
		}
		return constructed({ ...line, role, content }, ctx);
	}

	function constructed(line: AnyRecord, ctx: ExtensionContext): AnyRecord | undefined {
		const role = typeof line.role === "string" ? line.role : "custom";
		if (role === "custom" || role === "user") {
			const content = normalizeContent(role, line.content);
			if (typeof content !== "string" && !Array.isArray(content)) return undefined;
			return role === "user"
				? { role: "user", content, timestamp: Date.now() }
				: {
						role: "custom",
						customType: line.customType ?? ADDED_TYPE,
						content,
						display: true,
						timestamp: Date.now(),
					};
		}
		if (role === "assistant") {
			const content = normalizeContent(role, line.content);
			if (!Array.isArray(content)) return undefined;
			return {
				role: "assistant",
				content,
				api: ctx.model?.api ?? "openai-responses",
				provider: ctx.model?.provider ?? "openai",
				model: ctx.model?.id ?? "unknown",
				usage: { ...ZERO_USAGE, cost: { ...ZERO_USAGE.cost } },
				stopReason: "stop",
				timestamp: Date.now(),
			} as never;
		}
		if (role === "toolResult") {
			const content = normalizeContent(role, line.content);
			if (!Array.isArray(content)) return undefined;
			return {
				role: "toolResult",
				toolCallId: line.toolCallId ?? "",
				toolName: line.toolName ?? "bash",
				content,
				isError: Boolean(line.isError),
				timestamp: Date.now(),
			};
		}
		return undefined;
	}

	/**
	 * Turn mirror lines into messages. A line whose id is known keeps the original object and only
	 * gets new content; one that matches a branch message by content reuses it; anything else is
	 * built from the line. Only messages the model actually rewrote are rebuilt.
	 */
	function fromLines(
		lines: AnyRecord[],
		pool: AnyRecord[],
		tail: AnyRecord[],
		ctx: ExtensionContext,
	): { messages: AnyRecord[]; ids: string[] } | undefined {
		const byId = new Map<string, AnyRecord>();
		for (let i = 0; i < items.length; i++) if (ids[i]) byId.set(ids[i], items[i]);
		const used = new Set<AnyRecord>();
		const messages: AnyRecord[] = [];
		const lineIds: string[] = [];

		for (const line of lines) {
			const id = typeof line.id === "string" && line.id ? line.id : newId();
			const original = byId.get(id);

			if (original && (line.content !== undefined || line.type)) {
				const content = Array.isArray(line.content) && line.content.some((p: AnyRecord) => p?.type === "image" && p.path && !p.data)
					? addedMessage(line, ctx)?.content
					: normalizeContent(original.role, line.content ?? [line]);
				if (typeof content !== "string" && !Array.isArray(content)) return undefined;
				messages.push({ ...original, content });
				lineIds.push(id);
				used.add(original);
				continue;
			}
			if (original && line.content === undefined) {
				messages.push(original);
				lineIds.push(id);
				used.add(original);
				continue;
			}

			const role = typeof line.role === "string" ? line.role : "custom";
			const wanted = normalizeContent(role, line.content ?? (line.type ? [line] : undefined));
			let matched: AnyRecord | undefined;
			if (wanted !== undefined) {
				for (const candidate of pool) {
					if (used.has(candidate)) continue;
					if (candidate.role !== role) continue;
					if (stable(candidate.content) !== stable(wanted)) continue;
					matched = candidate;
					break;
				}
			}
			if (matched) {
				messages.push(matched);
				lineIds.push(id);
				used.add(matched);
				continue;
			}
			const built = addedMessage(line, ctx) ?? constructed(line, ctx);
			if (!built) return undefined;
			messages.push(built);
			lineIds.push(id);
		}

		return { messages: [...messages, ...tail], ids: [...lineIds, ...tail.map(() => newId())] };
	}

	/**
	 * Keep tool calls and their results adjacent and complete: a call without a result gets an
	 * error result, a result without a call is dropped. Providers reject anything else.
	 */
	function repair(messages: AnyRecord[]): AnyRecord[] {
		const calls = new Set<string>();
		for (const message of messages) {
			if (message.role !== "assistant" || !Array.isArray(message.content)) continue;
			for (const part of message.content) if (part?.type === "toolCall" && part.id) calls.add(part.id);
		}
		const results = new Map<string, AnyRecord>();
		for (const message of messages) {
			if (message.role !== "toolResult") continue;
			if (calls.has(message.toolCallId)) results.set(message.toolCallId, message);
		}
		const out: AnyRecord[] = [];
		for (const message of messages) {
			if (message.role === "toolResult") continue;
			out.push(message);
			if (message.role !== "assistant" || !Array.isArray(message.content)) continue;
			for (const part of message.content) {
				if (part?.type !== "toolCall" || !part.id) continue;
				out.push(
					results.get(part.id) ?? {
						role: "toolResult",
						toolCallId: part.id,
						toolName: part.name ?? "bash",
						content: [
							{
								type: "text",
								text: "[harness] the tool result was removed from your transcript; the call is kept so the transcript stays valid]",
							},
						],
						isError: true,
						timestamp: Date.now(),
					},
				);
				results.delete(part.id);
			}
		}
		return out;
	}

	function parseLines(text: string): AnyRecord[] | undefined {
		const lines: AnyRecord[] = [];
		for (const raw of text.split("\n")) {
			const trimmed = raw.trim();
			if (!trimmed) continue;
			try {
				const line = JSON.parse(trimmed) as AnyRecord;
				if (!line || typeof line !== "object" || Array.isArray(line)) return undefined;
				lines.push(line);
			} catch {
				return undefined;
			}
		}
		return lines;
	}

	/** Adopt the file if the model changed it since it was written. Returns whether it was read. */
	function adoptIfEdited(ctx: ExtensionContext, pool: AnyRecord[] = []): boolean {
		const path = transcriptPath(ctx);
		let raw: string;
		try {
			raw = readFileSync(path, "utf-8");
		} catch {
			return false;
		}
		const hash = sha(raw);
		if (hash === writtenHash) return false;

		const lines = parseLines(raw);
		writtenHash = hash;
		if (!lines) {
			note("[harness] your edited transcript could not be parsed; the previous transcript is used.");
			return false;
		}
		const tail = items.slice(writtenCount);
		const built = fromLines(lines, pool, tail, ctx);
		if (!built) {
			note("[harness] your edited transcript has an entry that is neither text nor images; the previous transcript is used.");
			return false;
		}
		const before = writtenCount;
		items = repair(built.messages);
		ids = built.ids.slice(0, items.length);
		while (ids.length < items.length) ids.push(newId());
		for (const id of ids) {
			const match = /^m(\d+)$/.exec(id);
			if (match) nextId = Math.max(nextId, Number(match[1]) + 1);
		}
		editedPending = true;
		note(`[harness] loaded your edited transcript (${before} -> ${lines.length} lines).`);
		return true;
	}

	function meterLine(turn: number, ctx: ExtensionContext): string {
		// Never `getContextUsage()`'s token count: it measures Pi's session projection, which our edits do
		// not touch, and Pi only re-derives it when a context_edit or compaction invalidates it. The window
		// is Pi's and is safe to take from there.
		const window = ctx.getContextUsage()?.contextWindow;
		const real = lastContextTokens ?? ctx.getContextUsage()?.tokens ?? null;
		const shown =
			contextEst != null && real != null
				? `${real.toLocaleString()} → ≈${contextEst.toLocaleString()} (${percentChange(real, contextEst)})`
				: ((real ?? contextEst)?.toLocaleString() ?? "unknown");
		const context = window ? `${shown} / ${window.toLocaleString()} tokens` : `${shown} tokens`;
		const cost = ` | $${totals.cost.toFixed(2)}`;
		const elapsed = Math.max(0, Date.now() - startedAt) / 60000;
		return (
			`[harness] turn ${turn} | context ${context} | total in ${totals.input.toLocaleString()} ` +
			`(cached ${totals.cacheRead.toLocaleString()}) out ${totals.output.toLocaleString()}${cost} | ` +
			`${elapsed.toFixed(1)} min elapsed`
		);
	}

	function renderSystemPrompt(ctx: ExtensionContext): string | undefined {
		const path = promptPath(ctx);
		let template: string;
		try {
			template = readFileSync(path, "utf-8");
		} catch {
			return undefined; // not the Freehand project: leave Pi alone
		}
		const transcript = transcriptPath(ctx);
		let prompt = template
			.replaceAll("{transcript_path}", transcript)
			.replaceAll("{image_part}", '{"type":"image","path":"screenshot.png"}');
		if (ctx.mode === "tui" || ctx.mode === "rpc") {
			prompt +=
				"\nThis is an interactive session with a person. A reply without a tool call ends your turn and is " +
				"shown to them; their next message continues the session.\n";
		}
		return prompt;
	}

	/** FreeHand's framework hands the model exactly one tool. */
	function enforceLoadout(ctx: ExtensionContext) {
		if (!active(ctx)) return;
		pi.setActiveTools(["bash"]);
	}

	// ---- bash ------------------------------------------------------------------------------------ #
	// A same-named tool shadows Pi's built-in (an extension definition wins in Pi's tool registry),
	// so the model gets FreeHand's timeout default, detached-job hint and middle truncation.
	function middleTruncate(text: string, limit: number, fullPath?: string): string {
		if (limit <= 0 || text.length <= limit) return text;
		const head = Math.floor(limit / 2);
		const tail = limit - head;
		const removed = text.length - head - tail;
		const where = fullPath ? `; full output: ${fullPath}` : "";
		return `${text.slice(0, head)}\n…[${removed} chars truncated${where}]…\n${text.slice(-tail)}`;
	}

	pi.registerTool({
		name: "bash",
		label: "bash",
		description:
			"Run a bash command (bash -lc) in the working directory. Returns combined stdout+stderr and the " +
			"exit code; the process group is killed after timeout_s seconds (default 120). For a job that " +
			"should keep running, start it detached and log to a file: nohup CMD > LOG 2>&1 &  then read LOG later.",
		parameters: {
			type: "object",
			properties: {
				command: { type: "string" },
				timeout_s: { type: "integer", description: "seconds before the command is killed" },
			},
			required: ["command"],
			additionalProperties: false,
		} as never,
		async execute(toolCallId, params: AnyRecord, signal, _onUpdate, ctx) {
			const command = String(params?.command ?? "");
			const defaults = config(ctx);
			const raw = params?.timeout_s ?? defaults.bash_timeout_s ?? 120;
			const timeout = Number(raw);
			if (!Number.isFinite(timeout) || timeout < 1 || timeout > 86400) {
				return {
					content: [{ type: "text", text: `bash: timeout_s must be between 1 and 86400 seconds, got ${JSON.stringify(raw)}; the command was not run` }],
					details: { exitCode: 1 },
				};
			}
			if (signal?.aborted) {
				return { content: [{ type: "text", text: "[killed before it started]" }], details: { exitCode: 1 } };
			}

			const started = Date.now();
			const limit = Number(defaults.tool_output_max_chars ?? 40000);
			const result = await new Promise<{ output: string; code: number | null; killed: boolean }>((done) => {
				const child = spawn("bash", ["-lc", command], {
					cwd: ctx.cwd,
					detached: process.platform !== "win32",
					stdio: ["ignore", "pipe", "pipe"],
					env: process.env,
				});
				const chunks: string[] = [];
				let size = 0;
				const collect = (chunk: Buffer) => {
					if (size > 8_000_000) return;
					const text = chunk.toString("utf-8");
					chunks.push(text);
					size += text.length;
				};
				child.stdout?.on("data", collect);
				child.stderr?.on("data", collect);
				let killed = false;
				const kill = () => {
					if (killed) return;
					killed = true;
					try {
						process.kill(-child.pid!, "SIGKILL");
					} catch {
						child.kill("SIGKILL");
					}
				};
				const timer = setTimeout(kill, timeout * 1000);
				signal?.addEventListener("abort", kill, { once: true });
				child.on("error", (error) => {
					clearTimeout(timer);
					done({ output: `bash: could not start (${error.message})`, code: 1, killed });
				});
				child.on("close", (code) => {
					clearTimeout(timer);
					done({ output: chunks.join(""), code, killed });
				});
			});

			const seconds = (Date.now() - started) / 1000;
			const body = result.output.replace(/\n$/, "");
			let fullPath: string | undefined;
			if (limit > 0 && body.length > limit) {
				try {
					const outDir = join(dirname(transcriptPath(ctx)), "bash-output");
					mkdirSync(outDir, { recursive: true });
					fullPath = join(outDir, `${toolCallId}.txt`);
					writeFileSync(fullPath, result.output);
				} catch {
					fullPath = undefined;
				}
			}
			const shown = middleTruncate(body, limit, fullPath);
			const tail = result.killed ? `[killed after ${timeout}s timeout]` : `[exit ${result.code ?? 0}, ${seconds.toFixed(1)}s]`;
			return {
				content: [{ type: "text", text: `${shown.trim() ? `${shown}\n` : ""}${tail}` }],
				details: { exitCode: result.code ?? 0, wallTimeSeconds: seconds, killed: result.killed, fullOutputPath: fullPath },
			};
		},
	});

	// ---- events ---------------------------------------------------------------------------------- #
	pi.on("session_start", async (_event, ctx) => {
		startedAt = Date.now();
		totals = { input: 0, cacheRead: 0, output: 0, cost: 0 };
		reset();
		enforceLoadout(ctx);
	});

	pi.on("before_agent_start", async (_event, ctx) => {
		enforceLoadout(ctx);
		const systemPrompt = renderSystemPrompt(ctx);
		return systemPrompt ? { systemPrompt } : undefined;
	});

	pi.on("context", async (event, ctx) => {
		if (!active(ctx) || compacting) return;
		const pool = (event.messages as AnyRecord[]) ?? [];

		if (resetFromBranch) {
			items = pool.slice();
			ids = items.map(() => newId());
			poolLen = pool.length;
			extraSinceGood = [];
			editedPending = false;
			lastGood = items.slice();
			resetFromBranch = false;
			writeTranscript(ctx);
			return { messages: items };
		}

		if (!items.length) {
			// A resumed session: the file is the transcript. The branch is only a pool to reuse
			// untouched message objects from; the new prompt at the end is appended to it.
			if (adoptIfEdited(ctx, pool)) {
				const last = pool[pool.length - 1];
				if (
					last &&
					(last.role === "user" || last.role === "custom") &&
					stable(items[items.length - 1]?.content) !== stable(last.content)
				) {
					items.push(last);
					ids.push(newId());
					extraSinceGood.push(last);
				}
				editedPending = false;
				lastGood = items.slice();
				poolLen = pool.length;
				writeTranscript(ctx);
				return { messages: items };
			}
			// No file (a new session): Pi's messages are the transcript from here on.
			items = pool.slice();
			ids = items.map(() => newId());
			lastGood = items.slice();
			extraSinceGood = [];
			poolLen = pool.length;
			if (items.length) writeTranscript(ctx);
			return { messages: items };
		}

		// Pi rebuilds and clones its messages for every request, so identity cannot say what is new.
		// The branch grows by exactly the messages Pi appended since the last event; the ones we own
		// (assistant, tool results) were already added at `turn_end`, leaving user/extension messages.
		const fresh = Math.max(0, pool.length - poolLen);
		let added = 0;
		for (const message of fresh > 0 ? pool.slice(-fresh) : []) {
			if (message.role !== "user" && message.role !== "custom" && message.role !== "bashExecution") continue;
			items.push(message);
			ids.push(newId());
			extraSinceGood.push(message);
			added++;
		}
		poolLen = pool.length;
		const adopted = adoptIfEdited(ctx, pool);
		if (added || adopted) writeTranscript(ctx);
		return { messages: items };
	});

	pi.on("turn_end", async (event, ctx) => {
		if (!active(ctx)) return;
		const message = event.message as AnyRecord;
		const usage = message?.usage;
		if (usage) {
			totals.input += usage.input ?? 0;
			totals.cacheRead += usage.cacheRead ?? 0;
			totals.output += usage.output ?? 0;
			totals.cost += usage.cost?.total ?? 0;
			// What the request really cost in prompt tokens: FreeHand records the same number as
			// `last_context_tokens` (agent.py:1390) and drops its estimate whenever a real one arrives.
			// A failed request reports no usable number, which leaves the previous one in place.
			const prompt = (usage.input ?? 0) + (usage.cacheRead ?? 0) + (usage.cacheWrite ?? 0);
			if (prompt > 0) {
				lastContextTokens = prompt;
				contextEst = null;
			}
		}
		// A failed request never produced a turn: there is nothing to add to the transcript, and the
		// edited transcript it carried is not accepted. `agent_before_settle` restores it.
		if (message?.stopReason === "error") return;

		const tail = [message, ...((event.toolResults as AnyRecord[]) ?? [])];
		for (const message of tail) {
			items.push(message);
			ids.push(newId());
		}
		poolLen += 1 + ((event.toolResults as AnyRecord[]) ?? []).length;
		extraSinceGood = [];
		lastGood = items.slice();
		editedPending = false;

		const before = items;
		if (!compacting && adoptIfEdited(ctx)) {
			// The edit is what the next request carries, so the number must describe it before that request
			// reports real usage — scaled from the total of the request that just ran.
			contextEst = estimateTokens(lastContextTokens, before, items);
		}
		items.push({
			role: "custom",
			customType: METER_TYPE,
			content: meterLine(items.filter((m) => m.customType === METER_TYPE).length + 1, ctx),
			display: true,
			timestamp: Date.now(),
		});
		ids.push(newId());
		writeTranscript(ctx);
		return;
	});

	pi.on("agent_before_settle", async (event, ctx) => {
		if (!active(ctx) || event.outcome !== "error" || !editedPending || !lastGood) return;

		// The failed reply is a session entry of its own; it is hidden so the continuation ends on a
		// message the provider accepts (not an assistant error).
		const branch = (ctx.sessionManager.getBranch() as AnyRecord[]) ?? [];
		const errorEntry = [...branch]
			.reverse()
			.find(
				(entry) =>
					entry.type === "message" &&
					entry.message?.role === "assistant" &&
					(entry.message?.stopReason === "error" || entry.message?.errorMessage),
			);
		const reason = errorEntry?.message?.errorMessage
			? String(errorEntry.message.errorMessage).slice(0, 1500)
			: "the request failed";
		const restored = [
			...lastGood,
			...extraSinceGood,
			{
				role: "custom",
				customType: NOTE_TYPE,
				content: `[harness] the API rejected your edited transcript (${reason}); the last accepted transcript was restored.`,
				display: true,
				timestamp: Date.now(),
			},
		];
		items = restored;
		ids = restored.map(() => newId());
		extraSinceGood = [];
		lastGood = restored.slice();
		editedPending = false;
		writeTranscript(ctx);

		const entries: BoundaryDraft[] = [];
		if (errorEntry && typeof errorEntry.id === "string") {
			entries.push({ type: "context_edit", targetId: errorEntry.id, replacement: null });
		}
		return { entries, continue: true };
	});

	pi.on("session_before_compact", async () => {
		compacting = true;
	});
	pi.on("session_compact", async (_event, ctx) => {
		compacting = false;
		resetFromBranch = true;
		enforceLoadout(ctx);
	});
	pi.on("session_compact_failed", async () => {
		compacting = false;
	});
	pi.on("session_tree", async () => {
		resetFromBranch = true;
	});
}
