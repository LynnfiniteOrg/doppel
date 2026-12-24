import email.utils
import hashlib
import hmac
import http.client
import json
import os
import time
import urllib.parse
import urllib.request
from typing import Any, Dict, Optional, Tuple


def stripe_create_payment_intent(order_id: str, amount_cents: int) -> Dict[str, Any]:
    body = urllib.parse.urlencode(
        {
            "amount": str(amount_cents),
            "currency": "usd",
            "confirm": "true",
            "payment_method": "pm_card_visa",
            "automatic_payment_methods[enabled]": "true",
            "automatic_payment_methods[allow_redirects]": "never",
            "metadata[order_id]": order_id,
        }
    ).encode("utf-8")
    req = urllib.request.Request(
        "https://api.stripe.com/v1/payment_intents",
        data=body,
        method="POST",
        headers={
            "Authorization": "Bearer " + os.environ["STRIPE_API_KEY"],
            "Content-Type": "application/x-www-form-urlencoded",
        },
    )
    with urllib.request.urlopen(req, timeout=10) as resp:
        return json.loads(resp.read().decode("utf-8"))


def stripe_refund(payment_intent_id: str) -> Dict[str, Any]:
    body = urllib.parse.urlencode({"payment_intent": payment_intent_id}).encode("utf-8")
    req = urllib.request.Request(
        "https://api.stripe.com/v1/refunds",
        data=body,
        method="POST",
        headers={
            "Authorization": "Bearer " + os.environ["STRIPE_API_KEY"],
            "Content-Type": "application/x-www-form-urlencoded",
        },
    )
    with urllib.request.urlopen(req, timeout=10) as resp:
        return json.loads(resp.read().decode("utf-8"))


def verify_stripe_webhook(raw_body: bytes, sig_header: str, secret: str) -> bool:
    parts: Dict[str, str] = {}
    for item in sig_header.split(","):
        if "=" in item:
            k, v = item.split("=", 1)
            parts[k.strip()] = v.strip()
    ts_str = parts.get("t", "")
    v1 = parts.get("v1", "")
    if not ts_str or not v1:
        return False
    try:
        ts = int(ts_str, 10)
    except ValueError:
        return False
    if abs(int(time.time()) - ts) > 300:
        return False
    signed = (ts_str + ".").encode("utf-8") + raw_body
    expected = hmac.new(secret.encode("utf-8"), signed, hashlib.sha256).hexdigest()
    return hmac.compare_digest(expected, v1)


def send_email(to_addr: str, subject: str, text_body: str) -> Dict[str, Any]:
    payload = json.dumps(
        {
            "from": "orders@orders.doppel.test",
            "to": [to_addr],
            "subject": subject,
            "text": text_body,
            "headers": {"X-Message-Id": email.utils.make_msgid(domain="orders.doppel.test")},
        }
    ).encode("utf-8")
    req = urllib.request.Request(
        "https://api.resend.com/emails",
        data=payload,
        method="POST",
        headers={
            "Authorization": "Bearer " + os.environ["RESEND_API_KEY"],
            "Content-Type": "application/json",
        },
    )
    with urllib.request.urlopen(req, timeout=10) as resp:
        return json.loads(resp.read().decode("utf-8"))


def _direct_http(base_url: str, method: str, query_or_path: Optional[str], headers: Dict[str, str], body: Optional[bytes] = None) -> Tuple[int, bytes]:
    parsed = urllib.parse.urlparse(base_url)
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    target_path = query_or_path if query_or_path is not None else (parsed.path or "/")
    if parsed.scheme == "https":
        conn: http.client.HTTPConnection = http.client.HTTPSConnection(parsed.hostname, port, timeout=10)
    else:
        conn = http.client.HTTPConnection(parsed.hostname, port, timeout=10)
    try:
        conn.request(method, target_path, body=body, headers=headers)
        resp = conn.getresponse()
        return resp.status, resp.read()
    finally:
        conn.close()


def send_webhook(event_name: str, payload: Dict[str, Any]) -> None:
    sink = os.environ["WEBHOOK_SINK_URL"]
    raw = json.dumps({"event": event_name, **payload}).encode("utf-8")
    status, resp = _direct_http(
        sink,
        "POST",
        None,
        {"Content-Type": "application/json", "X-Event": event_name},
        body=raw,
    )
    if status >= 400:
        raise RuntimeError(f"webhook sink {sink} returned {status}: {resp!r}")


def fetch_tax(amount_cents: int) -> int:
    public_url = os.environ["PUBLIC_URL"]
    parsed = urllib.parse.urlparse(public_url)
    base_path = parsed.path.rstrip("/")
    path = f"{base_path}/internal/tax?amount={amount_cents}"
    status, raw = _direct_http(public_url, "GET", path, {})
    if status != 200:
        raise RuntimeError(f"tax service returned {status}: {raw!r}")
    data = json.loads(raw.decode("utf-8"))
    return int(data["tax_cents"])
