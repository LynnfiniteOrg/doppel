def seed(db, n):
    db.executescript("""
        CREATE TABLE accounts(id INTEGER PRIMARY KEY, balance INTEGER CHECK(balance>=0));
        CREATE TABLE entries(id INTEGER PRIMARY KEY, account INTEGER REFERENCES accounts,
                             amount INTEGER, memo TEXT);
        CREATE INDEX history ON entries(account,id);
    """)
    db.executemany("INSERT INTO accounts VALUES(?,10000)", ((i,) for i in range(n)))
    db.execute("INSERT INTO entries(account,amount,memo) SELECT id,balance,'Opening balance' FROM accounts")


def handle(db, action, key, value):
    if action == "balance":
        return db.execute("SELECT SUM(amount) FROM entries WHERE account=?", (key,)).fetchone()[0]
    if action == "audit":
        return db.execute("""SELECT COUNT(*) FROM accounts a JOIN
            (SELECT account,SUM(amount) AS total FROM entries GROUP BY account) e
            ON a.id=e.account WHERE a.balance<>e.total""").fetchone()[0]
    amount = {"transfer": 10, "reverse": -10, "salary": 100}[action]
    for account, delta in [(key, -amount), (value, amount)]:
        db.execute("UPDATE accounts SET balance=balance+? WHERE id=?", (delta, account))
        db.execute("INSERT INTO entries(account,amount,memo) VALUES(?,?,?)", (account, delta, action))
    return db.execute("SELECT balance FROM accounts WHERE id=?", (key,)).fetchone()[0]


cases = {
    "transfer": [("transfer", 0, 1, 9990), ("balance", 1, None, 10010)],
    "reverse": [("transfer", 0, 1, 9990), ("reverse", 0, 1, 10000)],
    "split-bill": [("transfer", i, 0, 9990) for i in range(1, 8)] + [("balance", 0, None, 10070)],
    "settlement": [("transfer", i, i+1, 10000 if i else 9990) for i in range(7)] + [("audit", 0, None, 0)],
    "payroll": [("salary", 0, i, 10000-100*i) for i in range(1, 32)] + [("audit", 0, None, 0)],
    "chargebacks": [op for i in range(1, 17) for op in
                    [("transfer", 0, i, 9990), ("reverse", 0, i, 10000)]],
}
