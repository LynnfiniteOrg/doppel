// Scenario: sign up, log in, read posts, write a post, comment, edit the post, delete the comment.
const base = process.env.APP_URL ?? "http://127.0.0.1:8090";

async function call(method, path, body, token) {
  const res = await fetch(base + path, {
    method,
    headers: { "content-type": "application/json", ...(token ? { authorization: token } : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const payload = res.status === 204 ? null : await res.json();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${JSON.stringify(payload)}`);
  return payload;
}

const user = await call("POST", "/api/collections/users/records", {
  email: "sam.rivera@example.com", password: "scenario-password", passwordConfirm: "scenario-password", name: "Sam Rivera",
});
const { token } = await call("POST", "/api/collections/users/auth-with-password", { identity: "sam.rivera@example.com", password: "scenario-password" });
const list = await call("GET", "/api/collections/posts/records?perPage=5&sort=title,body");
const post = await call("POST", "/api/collections/posts/records", { title: "Notes from the orchard", body: "First post.", author: user.id }, token);
const comment = await call("POST", "/api/collections/comments/records", { post: list.items[0].id, author: user.id, text: "Lovely read." }, token);
await call("PATCH", `/api/collections/posts/records/${post.id}`, { body: "First post, edited." }, token);
await call("GET", `/api/collections/posts/records/${post.id}?expand=author`);
await call("DELETE", `/api/collections/comments/records/${comment.id}`, undefined, token);
console.log(JSON.stringify({ posts_seen: list.totalItems, post: post.id }));
