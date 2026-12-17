// Seeds PocketBase through its API: a posts and a comments collection, users, posts and comments.
const base = process.env.APP_URL ?? process.env.DOPPEL_APP_URL;

async function call(method, path, body, token) {
  const res = await fetch(base + path, {
    method,
    headers: { "content-type": "application/json", ...(token ? { authorization: token } : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const payload = await res.json();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${JSON.stringify(payload)}`);
  return payload;
}

const words = "garden river lantern copper meadow harbor cedar velvet summit orchard ember quarry willow canyon prism falcon".split(" ");
const pick = (list) => list[Math.floor(Math.random() * list.length)];
const sentence = (n) => Array.from({ length: n }, () => pick(words)).join(" ");

const { token } = await call("POST", "/api/collections/_superusers/auth-with-password", {
  identity: process.env.PB_ADMIN_EMAIL,
  password: process.env.PB_ADMIN_PASSWORD,
});

// The runtime isolates probes and readiness uses a startup log. Keep this separate workaround:
// request logs also contain monotonic execTime values, which no shim fixes and which control diff
// cannot yet normalize reliably inside JSON strings.
await call("PATCH", "/api/settings", { logs: { maxDays: 0 } }, token);

const autodates = [
  { name: "created", type: "autodate", onCreate: true, onUpdate: false },
  { name: "updated", type: "autodate", onCreate: true, onUpdate: true },
];
const posts = await call("POST", "/api/collections", {
  name: "posts",
  type: "base",
  listRule: "",
  viewRule: "",
  createRule: "@request.auth.id != '' && author = @request.auth.id",
  updateRule: "author = @request.auth.id",
  deleteRule: "author = @request.auth.id",
  fields: [
    { name: "title", type: "text", required: true },
    { name: "body", type: "text" },
    { name: "author", type: "relation", collectionId: "_pb_users_auth_", maxSelect: 1 },
    ...autodates,
  ],
}, token);
await call("POST", "/api/collections", {
  name: "comments",
  type: "base",
  listRule: "",
  viewRule: "",
  createRule: "@request.auth.id != '' && author = @request.auth.id",
  deleteRule: "author = @request.auth.id",
  fields: [
    { name: "post", type: "relation", collectionId: posts.id, maxSelect: 1, cascadeDelete: true, required: true },
    { name: "author", type: "relation", collectionId: "_pb_users_auth_", maxSelect: 1 },
    { name: "text", type: "text", required: true },
    ...autodates,
  ],
}, token);

const users = [];
for (let i = 0; i < 30; i++) {
  users.push(await call("POST", "/api/collections/users/records", {
    email: `writer${i}@example.com`,
    password: "seeded-password",
    passwordConfirm: "seeded-password",
    name: `Writer ${i}`,
  }, token));
}
const postIds = [];
for (let i = 0; i < 300; i++) {
  const post = await call("POST", "/api/collections/posts/records", { title: sentence(3), body: sentence(40), author: pick(users).id }, token);
  postIds.push(post.id);
}
for (let i = 0; i < 600; i++) {
  await call("POST", "/api/collections/comments/records", { post: pick(postIds), author: pick(users).id, text: sentence(12) }, token);
}
console.log(JSON.stringify({ users: users.length, posts: postIds.length, comments: 600 }));
