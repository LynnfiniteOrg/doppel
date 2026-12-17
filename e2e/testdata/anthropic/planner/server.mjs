// A trip planner on Anthropic's Messages API, spoken over fetch: it extracts the request with a
// JSON schema, plans in a tool loop, retries an overloaded API, streams a summary and counts tokens.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
const BASE = process.env.ANTHROPIC_BASE_URL;
const MODEL = "claude-sonnet-5-5";
const SYSTEM = "You plan short trips. Use find_flights before suggesting a flight.";
const TOOLS = [{
  name: "find_flights", description: "Find flights to an airport",
  input_schema: { type: "object", properties: { to: { type: "string", pattern: "^[A-Z]{3}$" } }, required: ["to"] },
}];
const EXTRACT = {
  type: "object",
  properties: { destination: { type: "string" }, nights: { type: "integer", minimum: 1 } },
  required: ["destination", "nights"], additionalProperties: false,
};

async function api(path, body, attempt = 1) {
  const res = await fetch(BASE + path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "x-api-key": process.env.ANTHROPIC_API_KEY, "anthropic-version": "2023-06-01" },
    body: JSON.stringify(body),
  });
  if ((res.status === 529 || res.status === 429) && attempt < 3) return api(path, body, attempt + 1);
  if (!res.ok) throw new Error(`${path}: ${res.status} ${await res.text()}`);
  return { out: body.stream ? await res.text() : await res.json(), attempt };
}

async function plan(request) {
  const messages = [{ role: "user", content: request }];
  for (let turn = 0; turn < 4; turn++) {
    const { out, attempt } = await api("/v1/messages", { model: MODEL, max_tokens: 1024, system: SYSTEM, tools: TOOLS, messages });
    if (out.stop_reason !== "tool_use") {
      return { plan: out.content.filter((b) => b.type === "text").map((b) => b.text).join(""), attempts: attempt };
    }
    messages.push({ role: "assistant", content: out.content });
    const results = out.content.filter((b) => b.type === "tool_use").map((use) => ({
      type: "tool_result", tool_use_id: use.id,
      content: JSON.stringify(db.prepare("SELECT code, departs FROM flights WHERE destination = ?").all(use.input.to)),
    }));
    messages.push({ role: "user", content: results });
  }
  throw new Error("the tool loop did not end");
}

async function streamedSummary(request) {
  const { out } = await api("/v1/messages", {
    model: "claude-haiku-5-5", max_tokens: 200, stream: true, messages: [{ role: "user", content: `Summarize: ${request}` }],
  });
  let summary = "";
  for (const line of out.split("\n")) {
    if (!line.startsWith("data: ")) continue;
    const ev = JSON.parse(line.slice(6));
    if (ev.type === "content_block_delta" && ev.delta.type === "text_delta") summary += ev.delta.text;
  }
  return summary;
}

async function trip(request) {
  const { out: extracted } = await api("/v1/messages", {
    model: MODEL, max_tokens: 256, messages: [{ role: "user", content: request }],
    output_config: { format: { type: "json_schema", schema: EXTRACT } },
  });
  const { destination, nights } = JSON.parse(extracted.content[0].text);
  const { plan: text, attempts } = await plan(request);
  const summary = await streamedSummary(request);
  const { out: counted } = await api("/v1/messages/count_tokens", { model: MODEL, system: SYSTEM, tools: TOOLS, messages: [{ role: "user", content: request }] });
  const { lastInsertRowid } = db.prepare(
    "INSERT INTO trips (request, destination, nights, plan, summary, input_tokens, attempts) VALUES (?, ?, ?, ?, ?, ?, ?)",
  ).run(request, destination, nights, text, summary, counted.input_tokens, attempts);
  return { id: Number(lastInsertRowid), destination, nights, plan: text, attempts };
}

createServer(async (req, res) => {
  const send = (status, body) => { res.writeHead(status, { "Content-Type": "application/json" }); res.end(JSON.stringify(body)); };
  try {
    if (req.method === "GET" && req.url === "/health") return send(200, { ok: true });
    if (req.method === "POST" && req.url === "/trips") {
      let body = "";
      for await (const chunk of req) body += chunk;
      return send(201, await trip(JSON.parse(body).request));
    }
    send(404, { error: "not found" });
  } catch (err) {
    send(500, { error: String(err.message ?? err) });
  }
}).listen(Number(process.env.PORT));
