// Where the app keeps the files it writes, such as receipts. doppel points BOOKING_FILES_DIR at
// DOPPEL_FILES_DIR, which it snapshots, forks and diffs like the database.
export const filesDir = process.env.BOOKING_FILES_DIR ?? "data";
