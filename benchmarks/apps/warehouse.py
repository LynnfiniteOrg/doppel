def seed(db, n):
    db.executescript("""
        CREATE TABLE stock(sku INTEGER PRIMARY KEY, quantity INTEGER CHECK(quantity>=0));
        CREATE TABLE movements(id INTEGER PRIMARY KEY, sku INTEGER REFERENCES stock, delta INTEGER);
        CREATE INDEX by_sku ON movements(sku);
    """)
    db.executemany("INSERT INTO stock VALUES(?,100)", ((i,) for i in range(n)))


def handle(db, action, key, value):
    if action == "reconcile":
        return db.execute("SELECT SUM(quantity)-100*COUNT(*) FROM stock").fetchone()[0]
    delta = {"receive": value, "pick": -value}[action]
    db.execute("INSERT INTO movements(sku,delta) VALUES(?,?)", (key, delta))
    db.execute("UPDATE stock SET quantity=quantity+? WHERE sku=?", (delta, key))
    return db.execute("SELECT quantity FROM stock WHERE sku=?", (key,)).fetchone()[0]


cases = {
    "return-item": [("pick", 17, 3, 97), ("receive", 17, 3, 100)],
    "restock": [("receive", 500, 30, 130), ("reconcile", 0, None, 30)],
    "pick-list": [("pick", i * 997, i, 100 - i) for i in range(1, 8)] + [("reconcile", 0, None, -28)],
    "split-delivery": [("receive", 989, 5, 100 + i * 5) for i in range(1, 8)] + [("pick", 989, 35, 100)],
}
