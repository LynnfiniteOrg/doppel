// A small publishing app whose answers are text: an HTML page of many lines, a short robots.txt,
// and each article it publishes rendered to HTML and stored in a text column. The site's name is
// in all three, so changing it changes a few lines of each.
import { createServer } from "node:http";
import { DatabaseSync } from "node:sqlite";

const SITE = "The Doppel Gazette";

const db = new DatabaseSync(process.env.DATABASE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS articles (id INTEGER PRIMARY KEY, title TEXT NOT NULL, html TEXT NOT NULL)");

function render(title) {
  const lines = [`<article>`, `  <h1>${title}</h1>`];
  for (let i = 1; i <= 60; i++) lines.push(`  <p>Paragraph ${i} of ${title}, a line that never changes.</p>`);
  lines.push(`  <footer>Published by ${SITE}</footer>`, `</article>`);
  return lines.join("\n") + "\n";
}

function page() {
  const lines = ["<!DOCTYPE html>", "<html>", "<head>", `  <title>${SITE}</title>`, `  <meta property="og:site_name" content="${SITE}">`, "</head>", "<body>"];
  for (const { id, title } of db.prepare("SELECT id, title FROM articles ORDER BY id").all()) {
    lines.push(`  <a href="/articles/${id}">${title}</a>`);
  }
  for (let i = 1; i <= 60; i++) lines.push(`  <p>Front page line ${i}, the same in every version.</p>`);
  lines.push(`  <footer>${SITE}</footer>`, "</body>", "</html>");
  return lines.join("\n") + "\n";
}

function send(res, status, type, text) {
  res.writeHead(status, { "Content-Type": type });
  res.end(text);
}

createServer(async (req, res) => {
  const url = new URL(req.url, "http://app");
  if (url.pathname === "/health") return send(res, 200, "text/plain", "ok");
  if (url.pathname === "/" && req.method === "GET") return send(res, 200, "text/html; charset=utf-8", page());
  if (url.pathname === "/robots.txt") return send(res, 200, "text/plain", `# ${SITE}\nUser-agent: *\nAllow: /\n`);
  if (url.pathname === "/articles" && req.method === "POST") {
    let body = "";
    for await (const chunk of req) body += chunk;
    const { title } = JSON.parse(body);
    const { lastInsertRowid } = db.prepare("INSERT INTO articles (title, html) VALUES (?, ?)").run(title, render(title));
    return send(res, 201, "application/json", JSON.stringify({ id: Number(lastInsertRowid) }));
  }
  send(res, 404, "application/json", JSON.stringify({ error: "not found" }));
}).listen(Number(process.env.PORT));
