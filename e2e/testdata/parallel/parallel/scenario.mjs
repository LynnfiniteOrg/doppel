const app = process.env.DOPPEL_APP_URL;
const together = { "x-together": "1" };
const TOGETHER = true;
const ORDER = ["/save", "/styles.css"];

const get = async (path, headers = {}) => (await fetch(app + path, { method: path === "/save" ? "POST" : "GET", headers })).text();
if (TOGETHER) await Promise.all(ORDER.map((path) => get(path, together)));
else for (const path of ORDER) await get(path);
