package db

// ForSpace returns an immutable database view sharing the connection pool.
// Configuration (models, users and tool definitions) remains platform-wide;
// research queries explicitly use SpaceID. Never mutate a pool-wide current space.
func (d *DB) ForSpace(id int64) *DB {
	if id <= 0 {
		id = 1
	}
	return &DB{DB: d.DB, spaceID: id}
}

// SpaceID defaults to the legacy migration container for old internal callers.
// HTTP research requests require an explicit space before reaching those callers.
func (d *DB) SpaceID() int64 {
	if d.spaceID > 0 {
		return d.spaceID
	}
	return 1
}
