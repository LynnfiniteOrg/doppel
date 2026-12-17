from datetime import datetime, timezone
import json
import os
import secrets
import sys


def main() -> None:
    order_id = sys.argv[1] if len(sys.argv) > 1 else ""
    payload = {
        "order_id": order_id,
        "nonce": secrets.token_hex(8),
        "hash": str(hash("orders")),
        "pid": os.getpid(),
        "issued_at": datetime.now(timezone.utc).isoformat().replace("+00:00", "Z"),
    }
    print(json.dumps(payload))


if __name__ == "__main__":
    main()
