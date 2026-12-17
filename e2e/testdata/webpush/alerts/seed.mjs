// Two devices subscribe before the snapshot. The subscriptions (endpoints and keys) are stored in
// the app's database and reach the fake in every fork, because its address is the same everywhere
// and its keys are derived from a counter saved with the snapshot.
import { register, subscribe } from "./common.mjs";

const app = process.env.DOPPEL_APP_URL;
await register(app, "phone", await subscribe(process.env.VAPID_PUBLIC_KEY));
await register(app, "laptop", await subscribe(process.env.VAPID_PUBLIC_KEY));
