package sqlite

import (
	"context"
	"os"
	"path/filepath"
)

func (r *running) SnapshotRows(ctx context.Context, maxCacheBytes int64) map[string]int {
	if len(r.databases) != 1 || ctx.Err() != nil {
		return nil
	}
	info, err := os.Lstat(r.dir)
	if err != nil || !info.IsDir() || !canReadDirectly(r.dir, r.databases) {
		return nil
	}
	path := filepath.Join(r.dir, r.databases[0])
	d, ok := openDeltaDB(path, minDeltaBytes)
	if !ok {
		return nil
	}
	defer d.close()
	if d.info.Size() <= maxCacheBytes {
		return nil
	}
	tables, err := d.tables(ctx)
	if err != nil || !d.loadColumns(ctx, tables) {
		return nil
	}
	rows := make(map[string]int, len(tables))
	var minJSONBytes int64
	for _, t := range tables {
		if t.root < 2 || t.unsupported || len(t.Columns) == 0 {
			return nil
		}
		if _, err := primaryKey(ctx, d.db, t.Name); err != nil {
			return nil
		}
		var count int
		if err := d.db.QueryRowContext(ctx, "SELECT count(*) FROM "+quote(t.Name)+" NOT INDEXED").Scan(&count); err != nil {
			return nil
		}
		rows[t.Name] = count
		minRowBytes := 1
		for _, name := range t.Columns {
			minRowBytes += len(name) + len(`"":0,`)
		}
		minJSONBytes += int64(count) * int64(minRowBytes)
	}
	if minJSONBytes <= maxCacheBytes {
		return nil
	}
	var check string
	if err := d.db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&check); err != nil || check != "ok" {
		return nil
	}
	if same, err := sqliteFileUnchanged(path, d.info, d.header); err != nil || !same || !canReadDirectly(r.dir, r.databases) || ctx.Err() != nil {
		return nil
	}
	return rows
}
