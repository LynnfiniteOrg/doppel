const http = require("node:http");
const { DatabaseSync } = require("node:sqlite");
const db = new DatabaseSync(process.env.DOPPEL_SQLITE_PATH);
db.exec("CREATE TABLE IF NOT EXISTS requests (id INTEGER PRIMARY KEY, path TEXT)");
db.exec("CREATE TABLE IF NOT EXISTS shutdowns (id INTEGER PRIMARY KEY, phase TEXT)");
const server = http.createServer((req, res) => {
  if (req.url !== "/health") {
    db.prepare("INSERT INTO requests(path) VALUES (?)").run(req.url);
  }
  res.writeHead(200, { "Connection": "keep-alive", "Content-Type": "text/plain" });
  res.end("ok");
});
// Wait for the client to close idle keep-alive sockets rather than killing them
// server-side, matching servers whose graceful shutdown drains open sockets.
server.keepAliveTimeout = 60_000;
server.closeIdleConnections = () => {};
process.on("SIGTERM", () => {
  server.close(() => {
    if (!process.argv.includes("--log-only")) {
      db.prepare("INSERT INTO shutdowns(phase) VALUES (?)").run(process.env.DOPPEL_FORK || "snapshot");
    }
    db.close();
    console.log("CLEAN_SHUTDOWN");
    process.exit(0);
  });
});
server.listen({ port: Number(process.env.DOPPEL_PORT), host: "127.0.0.1" });
