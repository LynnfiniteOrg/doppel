// Signs Bob in while the snapshot is built, so every fork starts with his session and its access
// token already in the database.
import { signIn } from "./browser.mjs";

await signIn("?as=bob");
