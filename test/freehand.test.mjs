import assert from "node:assert/strict";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = dirname(dirname(fileURLToPath(import.meta.url)));
const { default: freehand } = await import(join(root, ".pi/extensions/freehand.ts"));

const dir = mkdtempSync(join(tmpdir(), "freehand-test-"));
mkdirSync(join(dir, ".pi/freehand"), { recursive: true });
writeFileSync(join(dir, ".pi/freehand/prompt.md"), readFileSync(join(root, ".pi/freehand/prompt.md")));

const sessionFile = join(dir, "session.jsonl");
writeFileSync(sessionFile, '{"type":"session"}\n');
const transcript = join(dir, "session.freehand-transcript.jsonl");

let branch = [];
const ctx = {
	cwd: dir,
	mode: "print",
	model: { id: "test-model", api: "openai-responses", provider: "openai" },
	sessionManager: { getSessionFile: () => sessionFile, getBranch: () => branch },
	getContextUsage: () => ({ tokens: 1234, contextWindow: 200000, percent: 0.6 }),
};

const handlers = new Map();
const tools = new Map();
let active = [];
const pi = {
	on(name, fn) { if (!handlers.has(name)) handlers.set(name, []); handlers.get(name).push(fn); },
	registerTool(tool) { tools.set(tool.name, tool); },
	setActiveTools(names) { active = names; },
};
freehand(pi);

const run = async (name, event) => {
	let result;
	for (const fn of handlers.get(name) ?? []) result = await fn(event, ctx);
	return result;
};

const lines = () => {
	const text = readFileSync(transcript, "utf-8").trim();
	return text ? text.split("\n").map((l) => JSON.parse(l)) : [];
};
const write = (ls) => writeFileSync(transcript, ls.map((l) => JSON.stringify(l)).join("\n") + "\n");

const user = (text) => ({ role: "user", content: [{ type: "text", text }], timestamp: Date.now() });
const assistant = (content, extra = {}) => ({
	role: "assistant",
	content,
	api: "openai-responses",
	provider: "openai",
	model: "test-model",
	usage: { input: 10, output: 5, cacheRead: 2, cacheWrite: 0, totalTokens: 17, cost: { total: 0.01 } },
	stopReason: "stop",
	timestamp: Date.now(),
	...extra,
});
const toolResult = (id, text) => ({
	role: "toolResult", toolCallId: id, toolName: "bash", content: [{ type: "text", text }], isError: false, timestamp: Date.now(),
});

await run("session_start", { type: "session_start", reason: "new" });

// ---- turn 1: the file is written before the request and after the turn ----------------------
const u1 = user("hello");
let messages = [u1];
let out = await run("context", { type: "context", messages: [...messages] });
assert.deepEqual(out.messages, [u1], "unchanged context is passed through");
assert.equal(lines().length, 1, "user message is in the file before the request");
assert.equal(lines()[0].role, "user");

const a1 = assistant([{ type: "text", text: "hi" }]);
await run("turn_end", { type: "turn_end", turnIndex: 0, message: a1, toolResults: [], messageEntryId: "e1", toolResultEntryIds: [], contextEntries: [], contextMessages: [u1], llmMessages: [], pendingMessages: [], canContinue: false, outcome: "completed", entries: [] });
let file = lines();
assert.equal(file.length, 3, "user, assistant and meter");
assert.equal(file[1].role, "assistant");
// the figure is the request's own usage (input 10 + cacheRead 2), not the 1,234 stubbed below it
assert.match(file[2].content, /^\[harness\] turn 1 \| context 12 \/ 200,000 tokens \| total in 10 \(cached 2\) out 5 \| \$0\.01 \| 0\.0 min elapsed$/, "FreeHand meter format");

// ---- turn 2: delete the assistant, add a line, reorder --------------------------------------
file.splice(1, 1);
write([{ role: "user", content: "INJECTED" }, ...file]);
const u2 = user("second");
messages = [u1, a1, u2];
out = await run("context", { type: "context", messages: [...messages] });
const texts = out.messages.map((m) => String(JSON.stringify(m.content)).replace(/^"|"$/g, ""));
assert.deepEqual(texts.slice(0, 2), ["INJECTED", '[{"type":"text","text":"hello"}]'], "addition and reorder are adopted");
assert.ok(!texts.includes('[{"type":"text","text":"hi"}]'), "the deleted assistant message is gone");
assert.equal(out.messages[0].role, "user", "an added line reaches the model, in the role it names");
assert.ok(out.messages.includes(u2), "the new prompt is appended");
assert.ok(out.messages.indexOf(u2) > out.messages.indexOf(u1), "the new prompt comes last");
assert.match(readFileSync(transcript, "utf-8"), /INJECTED/, "the file is rewritten to what is sent");

// ---- turn 3: mid-turn edit is adopted at turn_end, tool call and result stay paired ----------
const call = { type: "toolCall", id: "c1", name: "bash", arguments: { command: "true" } };
const a2 = assistant([{ type: "text", text: "running" }, call], { stopReason: "toolUse" });
const r1 = toolResult("c1", "ok");
messages = [...out.messages, a2];
out = await run("context", { type: "context", messages: [...messages] });
// the model edits the file while the tool runs: drop the injected line
write(lines().filter((l) => !String(l.content).includes("INJECTED")));
await run("turn_end", { type: "turn_end", turnIndex: 1, message: a2, toolResults: [r1], messageEntryId: "e2", toolResultEntryIds: ["e3"], contextEntries: [], contextMessages: [], llmMessages: [], pendingMessages: [], canContinue: true, outcome: "completed", entries: [] });
file = lines();
assert.ok(!file.some((l) => String(l.content).includes("INJECTED")), "mid-turn deletion survives turn_end");
const roles = file.map((l) => l.role);
const lastCall = roles.lastIndexOf("assistant");
assert.equal(roles[lastCall + 1], "toolResult", "the tool result stays right after its call");
assert.equal(roles[roles.length - 1], "custom", "the meter closes the turn");

// ---- turn 4: unpaired results are dropped / missing results are filled -----------------------
file = lines();
file.push({ role: "assistant", content: [{ type: "toolCall", id: "c2", name: "bash", arguments: { command: "true" } }] });
write(file);
messages = [u1, u2];
out = await run("context", { type: "context", messages: [...messages] });
const repaired = out.messages;
const idx = repaired.findIndex((m) => m.role === "assistant" && m.content.some((p) => p?.type === "toolCall" && p.id === "c2"));
assert.ok(idx >= 0, "added assistant tool call is present");
assert.equal(repaired[idx + 1].role, "toolResult", "a missing result is synthesized right after the call");
assert.equal(repaired[idx + 1].toolCallId, "c2");

// an orphan result is dropped
write([...lines().filter((l) => !(l.role === "toolResult" && l.toolCallId === "c2")), { role: "toolResult", toolCallId: "nope", toolName: "bash", content: [{ type: "text", text: "x" }] }]);
out = await run("context", { type: "context", messages: [{ role: "user", content: "go" }] });
assert.ok(!out.messages.some((m) => m.role === "toolResult" && m.toolCallId === "nope"), "an orphan result is dropped");

// ---- turn 5: revert-to-last-good on an error --------------------------------------------------
const beforeRevert = out.messages;
const badUser = user("to be rejected");
write([...lines(), { role: "user", content: "EDIT THAT FAILS" }]);
out = await run("context", { type: "context", messages: [...beforeRevert, badUser] });
assert.ok(JSON.stringify(out.messages).includes("EDIT THAT FAILS"), "the edit is what would be sent");
const errorMessage = assistant([{ type: "text", text: "" }], { stopReason: "error", errorMessage: "HTTP 400 invalid transcript" });
branch = [
	{ type: "message", id: "some-entry", message: user("earlier") },
	{ type: "message", id: "bad-assistant", message: errorMessage },
];
const settle = await run("agent_before_settle", {
	type: "agent_before_settle",
	outcome: "error",
	entries: [],
	continue: false,
	contextEntries: [{ sourceEntry: { type: "message", id: "bad-assistant" }, messages: [errorMessage] }],
	contextMessages: [...out.messages, errorMessage],
	llmMessages: [],
	pendingMessages: [],
	canContinue: false,
});
assert.equal(settle.continue, true, "the run continues after restoring");
assert.deepEqual(settle.entries, [{ type: "context_edit", targetId: "bad-assistant", replacement: null }], "the rejected reply is hidden");
assert.ok(!readFileSync(transcript, "utf-8").includes("EDIT THAT FAILS"), "the rejected edit is gone");
assert.match(readFileSync(transcript, "utf-8"), /last accepted transcript was restored/);
assert.ok(readFileSync(transcript, "utf-8").includes("to be rejected"), "the user's prompt survives the revert");

// ---- turn 6: resume adopts the file, edits included ------------------------------------------
await run("session_start", { type: "session_start", reason: "resume" });
const resumedUser = user("after resume");
out = await run("context", { type: "context", messages: [...beforeRevert, resumedUser] });
assert.ok(JSON.stringify(out.messages).includes("last accepted transcript was restored"), "edits in the file survive resume");
assert.ok(out.messages.includes(resumedUser), "the new prompt is appended");
const resumedFile = lines();
const ids = resumedFile.map((l) => l.id);
assert.equal(new Set(ids).size, ids.length, "every line keeps a unique id across resume");
for (const [i, line] of resumedFile.entries()) {
	const content = JSON.stringify(line.content);
	if (content.includes("last accepted transcript was restored")) assert.equal(line.role, "custom", `line ${i} keeps its role`);
}

// ---- images: an added image line is loaded and reaches the model ------------------------------
const png = join(dir, "shot.png");
writeFileSync(png, Buffer.from(
	"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
	"base64",
));
write([...lines(), { role: "user", content: [{ type: "image", path: "shot.png" }] }]);
out = await run("context", { type: "context", messages: [] });
const withImage = out.messages.find((m) => Array.isArray(m.content) && m.content[0]?.type === "image");
assert.equal(withImage.role, "user", "an image line becomes a user message");
assert.equal(withImage.content[0].type, "image");
assert.equal(withImage.content[0].mimeType, "image/png");
assert.ok(withImage.content[0].data.length > 20, "the image is read from disk");

// ---- meter counts turns across the transcript ------------------------------------------------
const meters = lines().filter((l) => l.customType === "freehand-meter");
assert.ok(meters.length >= 1);
assert.match(meters[meters.length - 1].content, /^\[harness\] turn \d+ \|/);

// ---- the meter's number: the last request's usage, or the estimate of an adopted edit --------
const bigUsage = { input: 50000, output: 10, cacheRead: 0, cacheWrite: 0, totalTokens: 50010, cost: { total: 0.02 } };
const lastMeter = () => lines().filter((l) => l.customType === "freehand-meter").at(-1);
const endTurn = (turnIndex, message, toolResults = []) =>
	run("turn_end", { type: "turn_end", turnIndex, message, toolResults, messageEntryId: `e${turnIndex}`, toolResultEntryIds: [], contextEntries: [], contextMessages: [], llmMessages: [], pendingMessages: [], canContinue: true, outcome: "completed", entries: [] });
const bulkUser = user("run the bulk command");
const bulkCall = { type: "toolCall", id: "c9", name: "bash", arguments: { command: "seq 1 4000" } };
const bulkAssistant = assistant([bulkCall], { stopReason: "toolUse", usage: bigUsage });
const bulkResult = toolResult("c9", "z".repeat(20000));
const bulkPool = [bulkUser, bulkAssistant, bulkResult];
out = await run("context", { type: "context", messages: [bulkUser] });
await endTurn(90, bulkAssistant, [bulkResult]);
assert.match(lastMeter().content, /context 50,000 \/ 200,000 tokens/, "the meter reports the tokens of the request that just ran");

// the model drops the bulky result while the next turn runs
out = await run("context", { type: "context", messages: [...bulkPool] });
write(lines().filter((l) => !JSON.stringify(l.content).includes("zzzz")));
const droppedReply = assistant([{ type: "text", text: "dropped it" }], { usage: bigUsage });
await endTurn(91, droppedReply);
assert.match(
	lastMeter().content,
	/context 50,000 \u2192 \u2248[\d,]+ \(-[6-9]\d%\) \/ 200,000 tokens/,
	"an adopted edit is reported as an estimate of the edited transcript",
);

// the next request measures the edited transcript, and the real number takes over
out = await run("context", { type: "context", messages: [...bulkPool, droppedReply] });
await endTurn(92, assistant([{ type: "text", text: "ok" }], { usage: { input: 7000, output: 5, cacheRead: 0, cacheWrite: 0, totalTokens: 7005, cost: { total: 0.01 } } }));
assert.match(lastMeter().content, /context 7,000 \/ 200,000 tokens/, "a real measurement replaces the estimate");

// ---- bash tool: default timeout, truncation, exit tail ---------------------------------------
const bash = tools.get("bash");
assert.ok(bash, "the extension registers a bash tool");
const ok = await bash.execute("t1", { command: "printf hi; exit 3" }, undefined, undefined, ctx);
assert.match(ok.content[0].text, /^hi\n\[exit 3, [\d.]+s\]$/, "exit code and time are reported");
const slow = await bash.execute("t2", { command: "sleep 5", timeout_s: 1 }, undefined, undefined, ctx);
assert.match(slow.content[0].text, /\[killed after 1s timeout\]$/);
const bad = await bash.execute("t3", { command: "true", timeout_s: 0 }, undefined, undefined, ctx);
assert.match(bad.content[0].text, /timeout_s must be between 1 and 86400/);
writeFileSync(join(dir, ".pi/freehand/config.json"), JSON.stringify({ tool_output_max_chars: 20 }));
const long = await bash.execute("t4", { command: "printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'" }, undefined, undefined, ctx);
assert.match(long.content[0].text, /chars truncated/);
assert.ok(existsSync(long.details.fullOutputPath), "the full output is saved when truncation happens");
assert.equal(readFileSync(long.details.fullOutputPath, "utf-8"), "a".repeat(40), "the saved file holds every byte");
rmSync(join(dir, ".pi/freehand/config.json"));

// ---- prompt ------------------------------------------------------------------------------------
const rendered = await run("before_agent_start", { type: "before_agent_start", systemPrompt: "", systemPromptOptions: {}, messageType: "user", prompt: "x" });
const prompt = rendered.systemPrompt;
assert.ok(prompt.includes(transcript), "the prompt names the transcript file");
assert.ok(!prompt.includes("{transcript_path}") && !prompt.includes("{image_part}"), "placeholders are resolved");
assert.ok(!prompt.includes("This is an interactive session"), "print runs get prompt.md unchanged");
assert.equal(prompt.split("\n\n").length, 4, "FreeHand's four paragraphs");
ctx.mode = "tui";
const interactive = await run("before_agent_start", { type: "before_agent_start", systemPrompt: "", systemPromptOptions: {}, messageType: "user", prompt: "x" });
assert.ok(interactive.systemPrompt.includes("This is an interactive session"), "interactive runs get FreeHand's note");
ctx.mode = "print";
assert.deepEqual(active, ["bash"], "only bash is active");

console.log("ok");
rmSync(dir, { recursive: true, force: true });
