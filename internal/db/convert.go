package db

// boolToInt converts a bool to the integer representation used in SQLite CHECK
// constraints (0 or 1). PostgreSQL BOOLEAN columns also accept integer literals.
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
