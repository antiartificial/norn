package retention

import (
	"os"
	"testing"

	"norn/v2/api/internal/pgtest"
)

func TestMain(m *testing.M) {
	os.Exit(pgtest.RunMain(m))
}
