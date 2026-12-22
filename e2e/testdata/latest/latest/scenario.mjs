const app = process.env.DOPPEL_APP_URL;
const post = async (path, body) => {
  const res = await fetch(app + path, { method: "POST", body });
  if (!res.ok) throw new Error(`POST ${path}: ${res.status}`);
};
const extraReads = 0;

await post("/pings", "backup ok");
for (let i = 0; i < extraReads; i++) await (await fetch(app + "/pings")).text();
await post("/pings", "backup failed\ndisk full");
await post("/alert");
