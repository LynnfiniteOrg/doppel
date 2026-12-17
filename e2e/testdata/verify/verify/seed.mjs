// Creates the app's Verify service once, as an operator would in Twilio's console, and keeps its sid.
import { openDb, twilioClient } from "./common.mjs";

const db = openDb();
const service = await twilioClient().verify.v2.services.create({ friendlyName: "Booking" });
db.prepare("INSERT OR REPLACE INTO settings (key, value) VALUES ('verify_service', ?)").run(service.sid);
console.log("verify service", service.sid);
