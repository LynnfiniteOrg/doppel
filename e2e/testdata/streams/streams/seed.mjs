// A seed that draws ids itself and starts two programs in turn that do the same.
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { draw, save } from "./ids.mjs";

const ids = fileURLToPath(new URL("./ids.mjs", import.meta.url));
save([draw("seed")]);
for (const source of ["seed-program-1", "seed-program-2"]) {
  execFileSync(process.execPath, ["--experimental-sqlite", "--no-warnings", ids, source], { stdio: "inherit" });
}
