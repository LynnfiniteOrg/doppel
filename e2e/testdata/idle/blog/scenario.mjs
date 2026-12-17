// An editor publishes a post, and a reader reads it at once: whether the blog's webhook went out,
// which the blog records after it has answered the publish.
const APP = process.env.APP_URL;

const res = await fetch(APP + "/posts", {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ title: "Harbor lights" }),
});
const post = await res.json();
// With "wait", the scenario first waits until the blog is idle through doppel's endpoint, as a
// scenario does for what the automatic wait doesn't cover.
if (process.argv[2] === "inbound") {
  // A reply arrives by email at once, through the Mailgun fake's control endpoint, which a scenario
  // calls directly (not through doppel's proxy). It answers with the blog's answer.
  const r = await fetch(process.env.MAILGUN_URL + "/_doppel/inbound", {
    method: "POST",
    body: JSON.stringify({ from: "Ada <ada@example.com>", to: "reply@blog.example.com", subject: "Re: Harbor lights", text: "Lovely." }),
  });
  const out = await r.json();
  if (r.status !== 200) throw new Error("inbound: " + r.status + " " + JSON.stringify(out));
  console.log(JSON.stringify({ inboundSaw: out.response.saw }));
  process.exit(0);
}
if (process.argv[2] === "wait") {
  const w = await fetch(APP + "/_doppel/wait?timeout=10s");
  if (w.status !== 200) throw new Error("wait: " + w.status + " " + (await w.text()));
}
const read = await (await fetch(APP + "/posts/" + post.id)).json();
console.log(JSON.stringify({ delivered: read.delivered_status }));
