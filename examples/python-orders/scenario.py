import json
import os
import urllib.request

APP_URL = os.environ["APP_URL"].rstrip("/")


def call(method: str, path: str, body=None):
    data = None
    headers = {}
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(APP_URL + path, data=data, method=method, headers=headers)
    with urllib.request.urlopen(req, timeout=15) as resp:
        raw = resp.read().decode("utf-8")
        payload = json.loads(raw)
        if resp.status >= 400:
            raise RuntimeError(f"{method} {path}: {resp.status} {payload}")
        return payload


def main() -> None:
    cust = call("POST", "/customers", {"email": "linus@example.com", "name": "Linus"})["customer"]
    order = call("POST", "/orders", {"customer_id": cust["id"], "item": "Mechanical Keyboard", "amount_cents": 12000})["order"]
    call("POST", f"/orders/{order['id']}/pay", {})
    call("GET", "/_doppel/wait")
    paid = call("GET", f"/orders/{order['id']}")["order"]
    if paid["status"] != "paid":
        raise RuntimeError(f"expected paid after webhook wait, got {paid['status']}")
    call("POST", f"/orders/{order['id']}/cancel", {})
    call("GET", "/_doppel/wait")
    final = call("GET", f"/orders/{order['id']}")["order"]
    print(
        json.dumps(
            {
                "customer_id": cust["id"],
                "order_id": final["id"],
                "created_at": final["created_at"],
                "updated_at": final["updated_at"],
                "receipt_nonce": final["receipt_nonce"],
                "signature_hash": final["signature_hash"],
                "signer_pid": final["signer_pid"],
                "public_url": final["public_url"],
                "status": final["status"],
            }
        )
    )


if __name__ == "__main__":
    main()
