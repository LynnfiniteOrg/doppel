from datetime import datetime, timezone
import os
import sqlite3
import threading
from typing import Optional

_db_lock = threading.RLock()


def now_iso() -> str:
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def connect(db_path: Optional[str] = None) -> sqlite3.Connection:
    path = db_path or os.environ["ORDERS_DB"]
    conn = sqlite3.connect(path, timeout=10.0, isolation_level=None, check_same_thread=False)
    conn.row_factory = sqlite3.Row
    conn.execute("PRAGMA foreign_keys = ON")
    if os.name == "posix" and path == os.environ.get("DOPPEL_SQLITE_PATH"):
        conn.execute("PRAGMA journal_mode = WAL")
        if os.environ.get("DOPPEL_FORK"):
            conn.execute("PRAGMA synchronous = NORMAL")
    return conn


def init_schema(conn: sqlite3.Connection) -> None:
    with _db_lock:
        conn.executescript(
            """
            CREATE TABLE IF NOT EXISTS customers (
                id TEXT PRIMARY KEY,
                email TEXT NOT NULL UNIQUE,
                name TEXT NOT NULL,
                created_at TEXT NOT NULL
            );
            CREATE TABLE IF NOT EXISTS orders (
                id TEXT PRIMARY KEY,
                customer_id TEXT NOT NULL REFERENCES customers(id),
                item TEXT NOT NULL,
                amount_cents INTEGER NOT NULL,
                tax_cents INTEGER NOT NULL,
                status TEXT NOT NULL,
                payment_intent_id TEXT,
                receipt_nonce TEXT,
                signature_hash TEXT,
                signer_pid INTEGER,
                public_url TEXT NOT NULL,
                created_at TEXT NOT NULL,
                updated_at TEXT NOT NULL
            );
            CREATE TABLE IF NOT EXISTS order_events (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                order_id TEXT NOT NULL REFERENCES orders(id),
                kind TEXT NOT NULL,
                detail TEXT NOT NULL,
                created_at TEXT NOT NULL
            );
            """
        )


def run_locked(fn):
    with _db_lock:
        conn = connect()
        try:
            return fn(conn)
        finally:
            conn.close()
