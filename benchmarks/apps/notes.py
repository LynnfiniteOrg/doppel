def seed(db, n):
    db.execute("CREATE TABLE notes(id INTEGER PRIMARY KEY, body TEXT, pinned INTEGER)")
    db.executemany("INSERT INTO notes VALUES(?,?,0)", ((i, f"Draft {i}") for i in range(n)))


def handle(db, action, key, value):
    if action == "edit":
        db.execute("UPDATE notes SET body=? WHERE id=?", (value, key))
    elif action == "pin":
        db.execute("UPDATE notes SET pinned=1 WHERE id=?", (key,))
    elif action != "read":
        raise ValueError(action)
    return list(db.execute("SELECT body,pinned FROM notes WHERE id=?", (key,)).fetchone())


cases = {
    "edit-note": [("edit", 2, "Final", ["Final", 0]), ("read", 2, None, ["Final", 0])],
    "pin-note": [("pin", 5, None, ["Draft 5", 1]), ("read", 5, None, ["Draft 5", 1])],
}
