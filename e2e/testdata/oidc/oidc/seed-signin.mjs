// Signs Bob in while the snapshot is built, so every fork starts with his session, his tokens and
// the issuer they name already in the database.
import { signIn } from "./browser.mjs";

await signIn("?hint=bob@example.com");
