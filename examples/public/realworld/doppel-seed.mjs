// Adds realistic data through the RealWorld API, one request at a time. The repo's own seed
// (prisma db seed) stops early on a unique-constraint race between concurrent article inserts.
import prismaClient from "@prisma/client";
const base = (process.env.APP_URL ?? process.env.DOPPEL_APP_URL) + "/api";

async function call(method, path, body, token) {
  const res = await fetch(base + path, {
    method,
    headers: { "content-type": "application/json", ...(token ? { authorization: `Token ${token}` } : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${text}`);
  return text ? JSON.parse(text) : null;
}

const words = "garden river lantern copper meadow harbor cedar velvet summit orchard ember quarry willow canyon prism falcon".split(" ");
const pick = (list) => list[Math.floor(Math.random() * list.length)];
const sentence = (n) => Array.from({ length: n }, () => pick(words)).join(" ");

const users = [];
for (let i = 0; i < 40; i++) {
  const { user } = await call("POST", "/users", { user: { username: `writer${i}`, email: `writer${i}@example.com`, password: "seeded-password" } });
  users.push(user);
}
const slugs = [];
for (let i = 0; i < 200; i++) {
  const author = pick(users);
  const { article } = await call("POST", "/articles", {
    article: { title: `${sentence(3)} ${i}`, description: sentence(8), body: sentence(60), tagList: [pick(words), pick(words)] },
  }, author.token);
  slugs.push(article.slug);
}
for (let i = 0; i < 400; i++) {
  await call("POST", `/articles/${pick(slugs)}/comments`, { comment: { body: sentence(15) } }, pick(users).token);
}
for (let i = 0; i < 300; i++) {
  await call("POST", `/articles/${pick(slugs)}/favorite`, undefined, pick(users).token);
}
for (let i = 0; i < 80; i++) {
  await call("POST", `/profiles/${pick(users).username}/follow`, undefined, pick(users).token);
}
// The public article list only shows "demo" users' articles, and registration always creates
// non-demo users, so mark the seeded writers as demo with the app's own Prisma client.
const prisma = new prismaClient.PrismaClient();
await prisma.user.updateMany({ where: { username: { startsWith: "writer" } }, data: { demo: true } });
await prisma.$disconnect();
console.log(JSON.stringify({ users: users.length, articles: slugs.length, comments: 400 }));
