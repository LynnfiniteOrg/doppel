// A bookshop's support desk on OpenAI's API, spoken over fetch: it moderates each ticket,
// classifies it with a JSON schema, answers it in a tool loop, summarizes it in a stream, titles
// it with the Responses API and embeds it.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const db = new DatabaseSync(process.env.DATABASE_PATH);
const BASE = process.env.OPENAI_BASE_URL;
const SYSTEM = "You are the support assistant of a bookshop. Answer in one sentence.";
const TOOLS = [{
  type: "function",
  function: {
    name: "lookup_order", description: "Find an order by its id",
    parameters: { type: "object", properties: { order_id: { type: "string" } }, required: ["order_id"], additionalProperties: false },
    strict: true,
  },
}];
const CATEGORY = {
  type: "object",
  properties: { category: { type: "string", enum: ["order", "refund", "other"] }, urgent: { type: "boolean" } },
  required: ["category", "urgent"], additionalProperties: false,
};

async function api(path, body) {
  const res = await fetch(BASE + path, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${process.env.OPENAI_API_KEY}` },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw new Error(`${path}: ${res.status} ${await res.text()}`);
  return body.stream ? res.text() : res.json();
}

async function streamedSummary(text) {
  const raw = await api("/chat/completions", {
    model: "gpt-4o-mini", stream: true, stream_options: { include_usage: true },
    messages: [{ role: "user", content: `Summarize this ticket: ${text}` }],
  });
  let summary = "", tokens = 0;
  for (const line of raw.split("\n")) {
    if (!line.startsWith("data: ") || line === "data: [DONE]") continue;
    const chunk = JSON.parse(line.slice(6));
    for (const c of chunk.choices) summary += c.delta.content ?? "";
    if (chunk.usage) tokens = chunk.usage.total_tokens;
  }
  return { summary, tokens };
}

async function answer(text) {
  const messages = [{ role: "system", content: SYSTEM }, { role: "user", content: text }];
  for (let turn = 0; turn < 4; turn++) {
    const out = await api("/chat/completions", { model: "gpt-4o", messages, tools: TOOLS });
    const msg = out.choices[0].message;
    if (!msg.tool_calls) return msg.content;
    messages.push(msg);
    for (const call of msg.tool_calls) {
      const { order_id } = JSON.parse(call.function.arguments);
      const order = db.prepare("SELECT status FROM orders WHERE id = ?").get(order_id);
      messages.push({ role: "tool", tool_call_id: call.id, content: JSON.stringify(order ?? { error: "no such order" }) });
    }
  }
  throw new Error("the tool loop did not end");
}

async function ticket(text) {
  const mod = await api("/moderations", { model: "omni-moderation-latest", input: text });
  if (mod.results[0].flagged) {
    const { lastInsertRowid } = db.prepare("INSERT INTO tickets (text, status) VALUES (?, 'rejected')").run(text);
    return { id: Number(lastInsertRowid), status: "rejected" };
  }
  const classified = await api("/chat/completions", {
    model: "gpt-4o-mini",
    messages: [{ role: "system", content: "Classify the support ticket." }, { role: "user", content: text }],
    response_format: { type: "json_schema", json_schema: { name: "ticket", strict: true, schema: CATEGORY } },
  });
  const { category, urgent } = JSON.parse(classified.choices[0].message.content);
  const reply = await answer(text);
  const { summary, tokens } = await streamedSummary(text);
  const titled = await api("/responses", { model: "gpt-5-mini", instructions: "Five words at most.", input: `Title for: ${text}` });
  const title = titled.output.filter((o) => o.type === "message").flatMap((o) => o.content).map((c) => c.text).join("");
  const emb = await api("/embeddings", { model: "text-embedding-3-small", input: text, encoding_format: "base64" });
  const dimensions = Buffer.from(emb.data[0].embedding, "base64").length / 4;
  const { lastInsertRowid } = db.prepare(
    "INSERT INTO tickets (text, status, category, urgent, reply, summary, title, dimensions, tokens) VALUES (?, 'answered', ?, ?, ?, ?, ?, ?, ?)",
  ).run(text, category, urgent ? 1 : 0, reply, summary, title, dimensions, tokens);
  return { id: Number(lastInsertRowid), status: "answered", category, reply, title, dimensions };
}

createServer(async (req, res) => {
  const send = (status, body) => { res.writeHead(status, { "Content-Type": "application/json" }); res.end(JSON.stringify(body)); };
  try {
    if (req.method === "GET" && req.url === "/health") return send(200, { ok: true });
    if (req.method === "POST" && req.url === "/tickets") {
      let body = "";
      for await (const chunk of req) body += chunk;
      return send(201, await ticket(JSON.parse(body).text));
    }
    send(404, { error: "not found" });
  } catch (err) {
    send(500, { error: String(err.message ?? err) });
  }
}).listen(Number(process.env.PORT));
