package migrations

import (
	"database/sql/driver"
	"fmt"

	"modernc.org/sqlite"
)

// The capability belongs to the running binary, not a persistent database row.
// Older binaries lack this function and SQLite rejects their protected writes
// while preparing the trigger, including DELETEs that would match zero rows.
func init() {
	if err := sqlite.RegisterDeterministicScalarFunction("recordingmcp_consolidation_cleanup_v26", 0, func(_ *sqlite.FunctionContext, _ []driver.Value) (driver.Value, error) { return int64(1), nil }); err != nil {
		panic(err)
	}
}
func consolidationCleanupFenceStatements() []string {
	statements := []string{}
	for _, table := range []string{"forget_tombstones", "profile_control", "ai_note_suppressions"} {
		for _, operation := range []string{"INSERT", "UPDATE", "DELETE"} {
			statements = append(statements, fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS consolidation_cleanup_capability_%s_%s BEFORE %s ON %s BEGIN SELECT CASE WHEN recordingmcp_consolidation_cleanup_v26()<>1 THEN RAISE(ABORT,'consolidation cleanup capability required') END; END`, table, operation, operation, table))
		}
	}
	return statements
}
