import os
import sys

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from app.db import connect, init_schema, now_iso


def main() -> None:
    conn = connect()
    try:
        init_schema(conn)
        ts = now_iso()
        conn.execute(
            "INSERT OR IGNORE INTO customers (id, email, name, created_at) VALUES (?, ?, ?, ?)",
            ("cust_seed_1", "ada@example.com", "Ada Lovelace", ts),
        )
        conn.execute(
            "INSERT OR IGNORE INTO customers (id, email, name, created_at) VALUES (?, ?, ?, ?)",
            ("cust_seed_2", "grace@example.com", "Grace Hopper", ts),
        )
        public_url = os.environ.get("PUBLIC_URL", "http://orders.doppel.test")
        conn.execute(
            """
            INSERT OR IGNORE INTO orders (
                id, customer_id, item, amount_cents, tax_cents, status,
                payment_intent_id, receipt_nonce, signature_hash, signer_pid,
                public_url, created_at, updated_at
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            """,
            (
                "ord_seed_1",
                "cust_seed_1",
                "Analytical Engine Manual",
                2500,
                200,
                "paid",
                "pi_seed_1",
                "seednonce",
                "0",
                0,
                f"{public_url}/orders/ord_seed_1",
                ts,
                ts,
            ),
        )
    finally:
        conn.close()

    files_dir = os.environ["ORDERS_FILES_DIR"]
    os.makedirs(files_dir, exist_ok=True)
    with open(os.path.join(files_dir, "catalog.txt"), "w", encoding="utf-8") as f:
        f.write("keyboard: 12000\nmonitor: 35000\n")


if __name__ == "__main__":
    main()
