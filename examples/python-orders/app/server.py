from contextlib import closing
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import signal
import subprocess
import sys
import threading
import urllib.parse
import uuid

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))

from app.db import connect, init_schema, now_iso, run_locked
from app.services import (
    fetch_tax,
    send_email,
    send_webhook,
    stripe_create_payment_intent,
    stripe_refund,
    verify_stripe_webhook,
)

SIGN_SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "sign.py")


def _get_order(order_id: str):
    def _q(conn):
        row = conn.execute("SELECT * FROM orders WHERE id = ?", (order_id,)).fetchone()
        return dict(row) if row is not None else None

    return run_locked(_q)


def _get_customer(customer_id: str):
    def _q(conn):
        row = conn.execute("SELECT * FROM customers WHERE id = ?", (customer_id,)).fetchone()
        return dict(row) if row is not None else None

    return run_locked(_q)


def _list_events(order_id: str):
    def _q(conn):
        rows = conn.execute(
            "SELECT id, order_id, kind, detail, created_at FROM order_events WHERE order_id = ? ORDER BY id",
            (order_id,),
        ).fetchall()
        return [dict(r) for r in rows]

    return run_locked(_q)


class OrderHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, format: str, *args) -> None:
        return

    def _read_raw(self) -> bytes:
        length = int(self.headers.get("Content-Length", "0") or "0")
        return self.rfile.read(length) if length > 0 else b""

    def _read_json(self):
        raw = self._read_raw()
        if not raw:
            return {}
        return json.loads(raw.decode("utf-8"))

    def _json(self, status: int, payload) -> None:
        raw = json.dumps(payload).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self) -> None:
        parsed = urllib.parse.urlparse(self.path)
        path = parsed.path
        parts = [p for p in path.split("/") if p]

        if path == "/health":
            self._json(200, {"ok": True})
            return

        if path == "/internal/tax":
            qs = urllib.parse.parse_qs(parsed.query)
            amount = int(qs.get("amount", ["0"])[0])
            self._json(200, {"tax_cents": int(round(amount * 0.08))})
            return

        if len(parts) == 2 and parts[0] == "orders":
            order = _get_order(parts[1])
            if order is None:
                self._json(404, {"error": "order not found"})
                return
            self._json(200, {"order": order, "events": _list_events(parts[1])})
            return

        self._json(404, {"error": "not found"})

    def do_POST(self) -> None:
        raw = self._read_raw()
        parsed = urllib.parse.urlparse(self.path)
        path = parsed.path
        parts = [p for p in path.split("/") if p]

        if path == "/customers":
            body = json.loads(raw.decode("utf-8")) if raw else {}
            email_addr = str(body.get("email", "")).strip()
            name = str(body.get("name", "")).strip()
            if not email_addr or not name:
                self._json(400, {"error": "email and name are required"})
                return
            cid = f"cust_{uuid.uuid4()}"
            created = now_iso()

            def _ins(conn):
                conn.execute(
                    "INSERT INTO customers (id, email, name, created_at) VALUES (?, ?, ?, ?)",
                    (cid, email_addr, name, created),
                )

            run_locked(_ins)
            self._json(201, {"customer": {"id": cid, "email": email_addr, "name": name, "created_at": created}})
            return

        if path == "/orders":
            body = json.loads(raw.decode("utf-8")) if raw else {}
            customer_id = str(body.get("customer_id", "")).strip()
            item = str(body.get("item", "")).strip()
            amount_cents = int(body.get("amount_cents", 0))
            if not customer_id or not item or amount_cents < 1:
                self._json(400, {"error": "customer_id, item, and positive amount_cents are required"})
                return
            if _get_customer(customer_id) is None:
                self._json(404, {"error": "customer not found"})
                return
            oid = f"ord_{uuid.uuid4()}"
            tax_cents = fetch_tax(amount_cents)
            public_url = os.environ.get("PUBLIC_URL", "http://orders.doppel.test") + f"/orders/{oid}"
            ts = now_iso()

            def _ins(conn):
                conn.execute(
                    """
                    INSERT INTO orders (
                        id, customer_id, item, amount_cents, tax_cents, status,
                        public_url, created_at, updated_at
                    ) VALUES (?, ?, ?, ?, ?, 'pending', ?, ?, ?)
                    """,
                    (oid, customer_id, item, amount_cents, tax_cents, public_url, ts, ts),
                )

            run_locked(_ins)
            self._json(201, {"order": _get_order(oid)})
            return

        if len(parts) == 3 and parts[0] == "orders" and parts[2] == "pay":
            order_id = parts[1]
            order = _get_order(order_id)
            if order is None:
                self._json(404, {"error": "order not found"})
                return
            if order["status"] != "pending":
                self._json(409, {"error": "order is not pending"})
                return
            sign_res = subprocess.run(
                [sys.executable, SIGN_SCRIPT, order_id],
                capture_output=True,
                text=True,
                check=True,
            )
            sig_info = json.loads(sign_res.stdout)
            pi = stripe_create_payment_intent(order_id, int(order["amount_cents"]) + int(order["tax_cents"]))

            def _upd(conn):
                conn.execute(
                    """
                    UPDATE orders
                    SET payment_intent_id = ?, receipt_nonce = ?, signature_hash = ?, signer_pid = ?, updated_at = ?
                    WHERE id = ?
                    """,
                    (
                        pi["id"],
                        sig_info["nonce"],
                        sig_info["hash"],
                        int(sig_info["pid"]),
                        now_iso(),
                        order_id,
                    ),
                )

            run_locked(_upd)
            send_webhook("order.payment_requested", {"order_id": order_id, "payment_intent_id": pi["id"]})
            self._json(200, {"order": _get_order(order_id)})
            return

        if len(parts) == 3 and parts[0] == "orders" and parts[2] == "cancel":
            order_id = parts[1]
            order = _get_order(order_id)
            if order is None:
                self._json(404, {"error": "order not found"})
                return
            if not order["payment_intent_id"]:
                self._json(409, {"error": "order has no payment intent"})
                return
            refund = stripe_refund(order["payment_intent_id"])

            def _upd(conn):
                conn.execute(
                    "UPDATE orders SET status = 'cancelling', updated_at = ? WHERE id = ?",
                    (now_iso(), order_id),
                )

            run_locked(_upd)
            send_webhook("order.cancel_requested", {"order_id": order_id, "refund_id": refund["id"]})
            self._json(200, {"order": _get_order(order_id)})
            return

        if path == "/webhooks/stripe":
            secret = os.environ["STRIPE_WEBHOOK_SECRET"]
            sig = self.headers.get("Stripe-Signature", "")
            if not verify_stripe_webhook(raw, sig, secret):
                self._json(400, {"error": "invalid Stripe webhook signature"})
                return
            event = json.loads(raw.decode("utf-8"))
            etype = event.get("type")
            obj = event.get("data", {}).get("object", {})

            if etype == "payment_intent.succeeded":
                pi_id = obj["id"]

                def _find(conn):
                    row = conn.execute("SELECT * FROM orders WHERE payment_intent_id = ?", (pi_id,)).fetchone()
                    return dict(row) if row is not None else None

                order = run_locked(_find)
                if order and order["status"] == "pending":
                    ts = now_iso()

                    def _mark_paid(conn):
                        conn.execute(
                            "UPDATE orders SET status = 'paid', updated_at = ? WHERE id = ?",
                            (ts, order["id"]),
                        )
                        conn.execute(
                            "INSERT INTO order_events (order_id, kind, detail, created_at) VALUES (?, ?, ?, ?)",
                            (order["id"], "paid", pi_id, ts),
                        )

                    run_locked(_mark_paid)
                    receipt_dir = os.path.join(os.environ["ORDERS_FILES_DIR"], "receipts")
                    os.makedirs(receipt_dir, exist_ok=True)
                    receipt_path = os.path.join(receipt_dir, f"{order['id']}.txt")
                    with open(receipt_path, "w", encoding="utf-8") as f:
                        f.write(
                            f"order={order['id']}\n"
                            f"item={order['item']}\n"
                            f"amount_cents={order['amount_cents']}\n"
                            f"tax_cents={order['tax_cents']}\n"
                            f"nonce={order['receipt_nonce']}\n"
                            f"signer_pid={order['signer_pid']}\n"
                            f"url={order['public_url']}\n"
                            f"paid_at={ts}\n"
                        )
                    cust = _get_customer(order["customer_id"])
                    send_email(cust["email"], f"Order {order['id']} paid", f"Thank you for ordering {order['item']}.")
                    send_webhook("order.paid", {"order_id": order["id"], "status": "paid"})
            elif etype == "charge.refunded":
                pi_id = obj.get("payment_intent")

                def _find(conn):
                    row = conn.execute("SELECT * FROM orders WHERE payment_intent_id = ?", (pi_id,)).fetchone()
                    return dict(row) if row is not None else None

                order = run_locked(_find) if pi_id else None
                if order and order["status"] != "refunded":
                    ts = now_iso()

                    def _mark_refunded(conn):
                        conn.execute(
                            "UPDATE orders SET status = 'refunded', updated_at = ? WHERE id = ?",
                            (ts, order["id"]),
                        )
                        conn.execute(
                            "INSERT INTO order_events (order_id, kind, detail, created_at) VALUES (?, ?, ?, ?)",
                            (order["id"], "refunded", str(obj.get("id", "")), ts),
                        )

                    run_locked(_mark_refunded)
                    cust = _get_customer(order["customer_id"])
                    send_email(cust["email"], f"Order {order['id']} refunded", f"Refund issued for {order['item']}.")
                    send_webhook("order.refunded", {"order_id": order["id"], "status": "refunded"})

            self._json(200, {"received": True})
            return

        self._json(404, {"error": "not found"})


def main() -> None:
    # Keep the database open between requests so each handler can use a
    # private connection without forcing a checkpoint after every write.
    with closing(connect()) as database:
        init_schema(database)
        serve()


def serve() -> None:
    port = int(os.environ.get("PORT", "3000"))
    server = ThreadingHTTPServer(("127.0.0.1", port), OrderHandler)

    def _stop(_signum, _frame):
        threading.Thread(target=server.shutdown, daemon=True).start()

    for sig_name in ("SIGTERM", "SIGINT"):
        sig = getattr(signal, sig_name, None)
        if sig is not None:
            signal.signal(sig, _stop)

    try:
        # Check for graceful shutdown promptly, even after the final request.
        server.serve_forever(poll_interval=0.01)
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
