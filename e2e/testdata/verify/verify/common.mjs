// What the Verify fixture's seed and server share: the database and the official Twilio SDK. The
// SDK has no base-URL setting, so a custom HTTP client (its documented extension point) sends every
// request to TWILIO_API_BASE: Messages (api.twilio.com) and Verify (verify.twilio.com) alike.
import twilio from "twilio";
import { DatabaseSync } from "node:sqlite";

class BaseUrlClient extends twilio.RequestClient {
  constructor(base) {
    super();
    this.base = new URL(base);
  }
  request(opts) {
    const uri = new URL(opts.uri);
    uri.protocol = this.base.protocol;
    uri.host = this.base.host;
    return super.request({ ...opts, uri: uri.href });
  }
}

export function twilioClient() {
  const base = process.env.TWILIO_API_BASE;
  return twilio(process.env.TWILIO_ACCOUNT_SID, process.env.TWILIO_AUTH_TOKEN, base ? { httpClient: new BaseUrlClient(base) } : {});
}

export function openDb() {
  const db = new DatabaseSync(process.env.DATABASE_PATH);
  db.exec(`
    CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
    CREATE TABLE IF NOT EXISTS logins (id INTEGER PRIMARY KEY, contact TEXT NOT NULL, verification_sid TEXT, status TEXT);
  `);
  return db;
}
