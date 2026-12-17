// Scenario: register, log in, read the feed, publish an article, favorite and comment on another,
// follow its author, update the profile.
const base = (process.env.APP_URL ?? "http://127.0.0.1:3000") + "/api";

async function call(method, path, body, token) {
  const res = await fetch(base + path, {
    method,
    headers: { "content-type": "application/json", ...(token ? { authorization: `Token ${token}` } : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  const payload = text ? JSON.parse(text) : null;
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${text}`);
  return payload;
}

await call("POST", "/users", { user: { username: "samrivera", email: "sam.rivera@example.com", password: "scenario-password" } });
const { user } = await call("POST", "/users/login", { user: { email: "sam.rivera@example.com", password: "scenario-password" } });
const feed = await call("GET", "/articles?limit=5&offset=0", undefined, user.token);
const mine = await call("POST", "/articles", {
  article: { title: "Notes from the orchard", description: "A first post", body: "Apples, mostly.", tagList: ["garden", "notes"] },
}, user.token);
const other = feed.articles[0];
await call("POST", `/articles/${other.slug}/favorite`, undefined, user.token);
const { comment } = await call("POST", `/articles/${other.slug}/comments`, { comment: { body: "Lovely read." } }, user.token);
await call("POST", `/profiles/${encodeURIComponent(other.author.username)}/follow`, undefined, user.token);
await call("PUT", "/user", { user: { bio: "Writes about orchards." } }, user.token);
await call("GET", `/articles/${mine.article.slug}`, undefined, user.token);
await call("DELETE", `/articles/${other.slug}/comments/${comment.id}`, undefined, user.token);
console.log(JSON.stringify({ feed: feed.articlesCount, published: mine.article.slug }));
