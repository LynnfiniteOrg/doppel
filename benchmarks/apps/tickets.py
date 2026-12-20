def seed(db, n):
    db.executescript("""
        CREATE TABLE seats(id INTEGER PRIMARY KEY, section INTEGER, state TEXT, description TEXT);
        CREATE INDEX available ON seats(section,state);
        CREATE TABLE tickets(seat INTEGER PRIMARY KEY REFERENCES seats, customer INTEGER);
        CREATE INDEX sales ON tickets(customer);
    """)
    db.executemany("INSERT INTO seats VALUES(?,?,'free',?)",
                   ((i, i//100, f"Section {i//100} seat {i%100}") for i in range(n)))
    db.execute("UPDATE seats SET state='sold' WHERE id%2=1")
    db.execute("INSERT INTO tickets SELECT id,id+1000 FROM seats WHERE state='sold'")


def handle(db, action, key, value):
    if action == "sales":
        return db.execute("SELECT COUNT(*) FROM tickets JOIN seats ON id=seat WHERE customer=? AND state='sold'",
                          (value,)).fetchone()[0]
    old, new = {"hold": ("free", "held"), "release": ("held", "free"),
                "book": ("held", "sold"), "cancel": ("sold", "free")}[action]
    if not db.execute("UPDATE seats SET state=? WHERE id=? AND state=?", (new, key, old)).rowcount:
        return "unavailable"
    if action == "book":
        db.execute("INSERT INTO tickets VALUES(?,?)", (key, value))
    if action == "cancel":
        db.execute("DELETE FROM tickets WHERE seat=?", (key,))
    return new


cases = {
    "hold-release": [("hold", 0, None, "held"), ("release", 0, None, "free")],
    "competing-holds": [("hold", 0, None, "held"), ("hold", 0, None, "unavailable")],
    "family-booking": [op for i in range(4) for op in
                       [("hold", i*2, None, "held"), ("book", i*2, 1, "sold")]],
    "resale": [op for i in (1, 3) for op in [("cancel", i, None, "free"), ("hold", i, None, "held"),
                                            ("book", i, 5, "sold"), ("sales", 0, 5, (i+1)//2)]],
    "tour-group": [op for i in range(16) for op in
                   [("hold", i*1000, None, "held"), ("book", i*1000, 10, "sold")]],
    "block-cancellation": [("cancel", i*1000+1, None, "free") for i in range(31)] + [("sales", 0, 1001, 0)],
}
