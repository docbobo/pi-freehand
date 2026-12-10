/**
 * Freehand-on-Pi
 *
 * Rebuilds microsoft/FreeHand's four decisions on top of Pi:
 *
 *   strategy    the ~200-word prompt in .pi/freehand/prompt.md replaces Pi's system prompt
 *   execution   `bash` is the only tool
 *   memory      the model edits its own transcript file; this extension syncs the file
 *               back into the session as branch-local `context_edit` entries
 *   compaction  disabled in .pi/settings.json
 *
 * How the memory loop works, per turn:
 *
 *   1. Pi appends the assistant message and tool results to the session JSONL.
 *   2. On `turn_end` we re-read that file and compare it with the context Pi would send.
 *   3. An entry the model deleted becomes `context_edit` with `replacement: null`; an entry
 *      whose content the model rewrote becomes `context_edit` with the new content.
 *   4. Pi appends those edits, and the next provider request uses the model's version.
 *
 * The file is the model's working copy; the session log stays append-only, so edits are
 * branch-relative and navigating back to an earlier point restores the original context.
 */

import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

type AnyEntry = Record<string, any>;

interface ContextEditDraft {
	type: "context_edit";
	targetId: string;
	replacement: { content: unknown } | null;
}

interface CustomMessageDraft {
	type: "custom_message";
	customType: string;
	content: string;
	display: boolean;
}

const PROMPT_RELATIVE_PATH = join(".pi", "freehand", "prompt.md");
const METER_TYPE = "freehand-meter";
const EDITABLE_ROLES = new Set(["user", "assistant", "toolResult"]);

/**
 * Key-order-independent serialization, so a model that reformats an entry without
 * changing what it says does not produce a pointless edit.
 */
function stable(value: unknown): string {
	if (value === undefined) return "undefined";
	if (value === null || typeof value !== "object") return JSON.stringify(value) ?? "null";
	if (Array.isArray(value)) return `[${value.map(stable).join(",")}]`;
	const record = value as Record<string, unknown>;
	const keys = Object.keys(record).sort();
	return `{${keys.map((key) => `${JSON.stringify(key)}:${stable(record[key])}`).join(",")}}`;
}

/** Parse the transcript the model edited. Unparseable lines are left as Pi has them. */
function readTranscript(path: string): Map<string, AnyEntry> {
	const byId = new Map<string, AnyEntry>();
	let text: string;
	try {
		text = readFileSync(path, "utf-8");
	} catch {
		return byId;
	}
	for (const line of text.split("\n")) {
		const trimmed = line.trim();
		if (!trimmed) continue;
		try {
			const entry = JSON.parse(trimmed) as AnyEntry;
			if (entry && typeof entry.id === "string") byId.set(entry.id, entry);
		} catch {
			// Half-written or hand-edited line: ignore it and keep Pi's copy.
		}
	}
	return byId;
}

/** The content the model wrote into the transcript, or undefined when this entry is not rewritable. */
function proposedContent(source: AnyEntry, inFile: AnyEntry): unknown {
	if (source.type === "custom_message") {
		return inFile.type === "custom_message" ? inFile.content : undefined;
	}
	if (source.type !== "message") return undefined;

	const role = source.message?.role;
	if (!EDITABLE_ROLES.has(role)) return undefined;
	if (inFile.type !== "message" || inFile.message?.role !== role) return undefined;

	// An assistant message that carries tool calls cannot be rewritten without orphaning
	// its results, so for that entry only whole-message omission is offered.
	if (role === "assistant") {
		const parts = Array.isArray(source.message?.content) ? source.message.content : [];
		if (parts.some((part: AnyEntry) => part?.type === "toolCall")) return undefined;
	}
	return inFile.message?.content;
}

/** Turn transcript deletions and rewrites into branch-local context edits. */
function contextEdits(ctx: ExtensionContext): ContextEditDraft[] {
	const file = ctx.sessionManager.getSessionFile();
	if (!file || !existsSync(file)) return [];

	const inFile = readTranscript(file);
	const branch = ctx.sessionManager.getBranch() as AnyEntry[];
	const byId = new Map(branch.map((entry) => [entry.id, entry]));

	const omit = new Set<string>();
	const rewrite = new Map<string, unknown>();

	for (const projected of ctx.sessionManager.buildSessionProjection().entries) {
		const source = projected.sourceEntry as AnyEntry;
		// Empty means the entry is not model-visible, or a previous edit already removed it.
		if (projected.messages.length === 0) continue;
		if (source.type === "context_edit") continue;
		const editable =
			source.type === "custom_message" ||
			(source.type === "message" && EDITABLE_ROLES.has(source.message?.role));
		// Compaction and branch-summary entries carry model content but cannot be edited.
		if (!editable) continue;
		if (!byId.has(source.id)) continue;

		const fileEntry = inFile.get(source.id);
		if (!fileEntry) {
			omit.add(source.id);
			continue;
		}
		const proposed = proposedContent(source, fileEntry);
		if (proposed === undefined) continue;
		// A replacement must be a string or an array, matching what Pi's context_edit accepts. A
		// malformed rewrite would otherwise throw during boundary validation and discard this whole
		// turn's proposal (every edit plus the meter), so leave the entry untouched instead.
		if (typeof proposed !== "string" && !Array.isArray(proposed)) continue;
		// Compare against the content Pi would actually send — the projected message, which already
		// reflects any earlier context_edit — not the raw source entry. Otherwise a rewrite looks
		// different on every later turn and is re-emitted, and reverting to the original is impossible.
		const effective = (projected.messages[0] as AnyEntry)?.content;
		const role = source.message?.role;
		const normalized =
			(role === "assistant" || role === "toolResult") && typeof proposed === "string"
				? [{ type: "text", text: proposed }]
				: proposed;
		if (stable(normalized) !== stable(effective)) rewrite.set(source.id, proposed);
	}

	// A tool call without its results, or a result without its call, is rejected by the
	// provider, so omissions travel in complete assistant/tool-result groups.
	for (const id of [...omit]) {
		const entry = byId.get(id);
		if (entry?.type !== "message") continue;
		const role = entry.message?.role;
		const assistantId =
			role === "assistant" ? id : role === "toolResult" ? entry.parentId : undefined;
		if (!assistantId) continue;
		const assistant = byId.get(assistantId);
		if (!assistant) continue;
		const calls = Array.isArray(assistant.message?.content)
			? assistant.message.content.filter((part: AnyEntry) => part?.type === "toolCall")
			: [];
		if (calls.length === 0) continue;
		omit.add(assistantId);
		for (const child of branch) {
			if (child.parentId === assistantId) omit.add(child.id);
		}
	}

	const drafts: ContextEditDraft[] = [];
	for (const id of omit) {
		rewrite.delete(id);
		drafts.push({ type: "context_edit", targetId: id, replacement: null });
	}
	for (const [id, content] of rewrite) {
		drafts.push({ type: "context_edit", targetId: id, replacement: { content } });
	}
	return drafts;
}

/** Whether the assistant message asks for another turn by calling a tool. */
function hasToolCalls(message: unknown): boolean {
	const parts = (message as AnyEntry)?.content;
	return Array.isArray(parts) && parts.some((part: AnyEntry) => part?.type === "toolCall");
}

function meterLine(
	turn: number,
	usage: { tokens: number | null; contextWindow: number; percent: number | null } | undefined,
	cost: number,
	startedAt: number,
): string {
	const tokens = usage?.tokens != null ? `${usage.tokens.toLocaleString()} tok` : "tok unknown";
	const percent =
		usage?.percent != null
			? ` (${usage.percent.toFixed(1)}% of ${usage.contextWindow.toLocaleString()})`
			: "";
	const elapsed = Math.max(0, Math.round((Date.now() - startedAt) / 1000));
	return `turn ${turn} · context ${tokens}${percent} · cost $${cost.toFixed(4)} · elapsed ${elapsed}s`;
}

export default function freehand(pi: ExtensionAPI) {
	let startedAt = Date.now();
	let costTotal = 0;

	const promptPath = (ctx: ExtensionContext) => join(ctx.cwd, PROMPT_RELATIVE_PATH);

	function renderSystemPrompt(ctx: ExtensionContext): string | undefined {
		const path = promptPath(ctx);
		if (!existsSync(path)) return undefined; // not the Freehand project: leave Pi alone
		let template: string;
		try {
			template = readFileSync(path, "utf-8");
		} catch {
			return undefined;
		}
		const transcript =
			ctx.sessionManager.getSessionFile() ?? "(this session is not persisted to a file)";
		return template.replaceAll("{transcript_path}", transcript);
	}

	/** Freehand's framework hands the model exactly one tool. */
	function enforceLoadout(ctx: ExtensionContext) {
		if (!existsSync(promptPath(ctx))) return; // not the Freehand project: leave Pi alone
		pi.setActiveTools(["bash"]);
	}

	pi.on("session_start", async (_event, ctx) => {
		startedAt = Date.now();
		costTotal = 0;
		enforceLoadout(ctx);
	});

	pi.on("before_agent_start", async (_event, ctx) => {
		// Extensions that load after this one can register their tools behind our back, so the
		// loadout is re-asserted for every run rather than only at session start.
		enforceLoadout(ctx);
		const systemPrompt = renderSystemPrompt(ctx);
		return systemPrompt ? { systemPrompt } : undefined;
	});

	pi.on("turn_end", async (event, ctx) => {
		costTotal += (event.message as AnyEntry)?.usage?.cost?.total ?? 0;
		const meter = meterLine(event.turnIndex + 1, ctx.getContextUsage(), costTotal, startedAt);
		// The meter must reach the model on every turn it will act again, so there it goes in as a
		// model-visible custom message. On the closing turn nothing follows the run, and a trailing
		// custom message would also swallow `pi -p` output, so it becomes a display-only entry.
		const meterEntry = hasToolCalls(event.message)
			? ({ type: "custom_message", customType: METER_TYPE, content: meter, display: true } as const)
			: ({ type: "custom", customType: METER_TYPE, data: { meter } } as const);
		return {
			entries: [
				...(event.entries as Array<ContextEditDraft | CustomMessageDraft>),
				...contextEdits(ctx),
				meterEntry,
			] as never,
		};
	});
}
