// A text receipt for each paid booking, written under the app's files directory.
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { Row } from "./db.ts";
import { filesDir } from "./files.ts";

export async function writeReceipt(booking: Row, paidAt: string): Promise<void> {
  const dir = join(filesDir, "receipts");
  await mkdir(dir, { recursive: true });
  const receipt = [
    "Booking receipt",
    `Booking: ${booking.id}`,
    `Amount: ${booking.amount_cents} cents`,
    `Paid: ${paidAt}`,
    "",
  ].join("\n");
  await writeFile(join(dir, `${booking.id}.txt`), receipt, "utf8");
}
