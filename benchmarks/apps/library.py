def seed(db, n):
    db.executescript("""
        CREATE TABLE books(id INTEGER PRIMARY KEY, title TEXT);
        CREATE TABLE loans(book INTEGER PRIMARY KEY REFERENCES books, reader INTEGER, weeks INTEGER);
        CREATE INDEX by_reader ON loans(reader);
    """)
    db.executemany("INSERT INTO books VALUES(?,?)", ((i, f"Volume {i}") for i in range(n)))
    db.execute("INSERT INTO loans SELECT id,1,2 FROM books WHERE id%3=0")


def handle(db, action, key, value):
    if action == "borrow":
        db.execute("INSERT INTO loans VALUES(?,?,2)", (key, value))
    elif action == "return":
        db.execute("DELETE FROM loans WHERE book=?", (key,))
    elif action == "renew":
        db.execute("UPDATE loans SET weeks=weeks+2 WHERE book=?", (key,))
        return db.execute("SELECT weeks FROM loans WHERE book=?", (key,)).fetchone()[0]
    elif action != "catalogue":
        raise ValueError(action)
    return db.execute("SELECT COUNT(*) FROM books JOIN loans ON id=book WHERE reader=?", (value,)).fetchone()[0]


cases = {
    "borrow-return": [("borrow", 1, 2, 1), ("return", 1, 2, 0)],
    "extend-loan": [("borrow", 2, 2, 1), ("renew", 2, None, 4)],
    "reader-list": [("borrow", 3*i+1, 2, i+1) for i in range(7)] + [("catalogue", 0, 2, 7)],
    "renew-batch": [("renew", 3*i, None, 4) for i in range(8)],
}
