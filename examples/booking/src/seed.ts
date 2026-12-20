// Seeds rooms, slots, users and a booking history. Uses Math.random and randomUUID, so it is
// deterministic whenever the runtime's clock and randomness are (doppel provides both).
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { filesDir } from "./files.ts";
import { randomUUID } from "node:crypto";
import { open, type DB } from "./db.ts";

// The benchmark grows the number of rooms, customers and bookings together.
// Keep the same time window and occupancy distribution at every scale.
const flag = process.argv.slice(2).find(arg => arg.startsWith("--benchmark-"));
const scale = flag === undefined ? 1 : Number(/^--benchmark-(\d+)x$/.exec(flag)?.[1]);
if (!Number.isSafeInteger(scale) || scale < 1) throw new Error("Expected a positive benchmark scale, e.g. --benchmark-128x");
const counts = { rooms: 12 * scale, days: 75, hoursPerDay: 10, users: 2000 * scale, bookings: 5000 * scale };

const firstNames = ["Ava", "Ben", "Chloe", "Daniel", "Elena", "Felix", "Grace", "Hugo", "Isla", "Jonas", "Kira", "Liam", "Maya", "Noah", "Olivia", "Priya", "Quinn", "Ravi", "Sofia", "Tom", "Uma", "Victor", "Wen", "Yusuf", "Zoe"];
const lastNames = ["Abe", "Brown", "Chen", "Diaz", "Evans", "Fischer", "Garcia", "Hughes", "Ito", "Jensen", "Kowalski", "Lopez", "Moreau", "Nakamura", "Okafor", "Patel", "Rossi", "Silva", "Tanaka", "Weber"];
const roomNames = ["Studio", "Loft", "Garden Room", "Boardroom", "Booth", "Workshop"];

function pick<T>(items: T[]): T {
  return items[Math.floor(Math.random() * items.length)];
}

async function insertMany(db: DB, table: string, columns: string[], rows: unknown[][]): Promise<void> {
  const batch = 200;
  for (let i = 0; i < rows.length; i += batch) {
    const chunk = rows.slice(i, i + batch);
    const placeholders = chunk.map(() => `(${columns.map(() => "?").join(", ")})`).join(", ");
    await db.run(`INSERT INTO ${table} (${columns.join(", ")}) VALUES ${placeholders}`, chunk.flat());
  }
}

const db = await open();
if (await db.get("SELECT id FROM users LIMIT 1")) {
  console.error("seed: database already has users; refusing to seed twice");
  process.exit(1);
}

const today = new Date();
today.setUTCHours(0, 0, 0, 0);
const day = 24 * 60 * 60 * 1000;

const rooms = Array.from({ length: counts.rooms }, (_, i) => [randomUUID(), `${pick(roomNames)} ${i + 1}`, 2000 + Math.floor(Math.random() * 16) * 500]);

// Slots run from 30 days ago to 45 days ahead, one per hour from 08:00.
const slots: unknown[][] = [];
for (const [roomId] of rooms) {
  for (let d = -30; d < counts.days - 30; d++) {
    for (let h = 0; h < counts.hoursPerDay; h++) {
      slots.push([randomUUID(), roomId, new Date(today.getTime() + d * day + (8 + h) * 3600_000).toISOString(), "open"]);
    }
  }
}

const users = Array.from({ length: counts.users }, (_, i) => {
  const first = pick(firstNames);
  const last = pick(lastNames);
  const signedUp = new Date(today.getTime() - Math.floor(Math.random() * 365) * day).toISOString();
  // Fictional numbers: the 555-01xx range is reserved for them.
  const phone = `+1202555${String(100 + (i % 100)).padStart(4, "0")}`;
  return [randomUUID(), `${first}.${last}.${i}@example.com`.toLowerCase(), `${first} ${last}`, signedUp, phone];
});

// Shuffle slot order, then book the first slots: most paid, some cancelled (which frees the slot).
const order = slots.map((_, i) => i);
for (let i = order.length - 1; i > 0; i--) {
  const j = Math.floor(Math.random() * (i + 1));
  [order[i], order[j]] = [order[j], order[i]];
}
const priceOf = new Map(rooms.map(([id, , price]) => [id, price]));
const bookings: unknown[][] = [];
for (let i = 0; i < counts.bookings; i++) {
  const slot = slots[order[i]];
  const cancelled = Math.random() < 0.15;
  if (!cancelled) slot[3] = "booked";
  const user = pick(users);
  const created = new Date(Math.min(Date.parse(String(slot[2])), today.getTime()) - (1 + Math.floor(Math.random() * 20)) * day).toISOString();
  bookings.push([randomUUID(), user[0], slot[0], cancelled ? "cancelled" : "paid", priceOf.get(slot[1]), `pi_seed_${i + 1}`, created, created]);
}

await db.tx(async (tx) => {
  await insertMany(tx, "rooms", ["id", "name", "price_cents"], rooms);
  await insertMany(tx, "slots", ["id", "room_id", "starts_at", "status"], slots);
  await insertMany(tx, "users", ["id", "email", "name", "created_at", "phone"], users);
  await insertMany(tx, "bookings", ["id", "user_id", "slot_id", "status", "amount_cents", "payment_intent_id", "created_at", "updated_at"], bookings);
});
await db.close();
await mkdir(filesDir, { recursive: true });
await writeFile(join(filesDir, "terms.txt"), "Booking terms\nCancellation refunds the full payment.\n", "utf8");
console.log(JSON.stringify({ rooms: rooms.length, slots: slots.length, users: users.length, bookings: bookings.length }));
