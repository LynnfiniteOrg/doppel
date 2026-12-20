def seed(db, n):
    db.execute("CREATE TABLE links(id INTEGER PRIMARY KEY, alias TEXT UNIQUE, hits INTEGER)")
    db.executemany("INSERT INTO links VALUES(?,?,0)", ((i, f"page-{i}") for i in range(n)))


def handle(db, action, key, value):
    if action == "rename":
        db.execute("UPDATE links SET alias=? WHERE id=?", (value, key))
    elif action == "visit":
        db.execute("UPDATE links SET hits=hits+1 WHERE alias=?", (key,))
    else:
        raise ValueError(action)
    return db.execute("SELECT SUM(hits) FROM links").fetchone()[0]


cases = {
    "repeat-visit": [("visit", "page-3", None, 1), ("visit", "page-3", None, 2)],
    "move-alias": [("rename", 6, "docs", 0), ("visit", "docs", None, 1)],
}
