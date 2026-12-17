import { openDb } from "./common.mjs";

const db = openDb();
db.prepare("INSERT INTO users (email, name) VALUES (?, ?)").run("grace@example.com", "Grace");
// Like Ghost's mailgun_base_url setting: the provider's base URL, stored once and used from then on.
if (process.env.STORE_MAIL_API_URL) db.prepare("INSERT INTO settings (key, value) VALUES ('mail_api_url', ?)").run(process.env.MAIL_API_URL);
