// A file whose name holds a slash is handed to QStash, and a schedule is made with a query.
const res = await fetch(process.env.APP_URL + "/files", {
  method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ name: "a/b" }),
});
if (res.status !== 201) throw new Error(`files: ${res.status} ${await res.text()}`);
