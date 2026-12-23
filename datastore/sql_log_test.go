package datastore

import (
	"bytes"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// A failed or slow statement goes to the pod log without its values.
func TestFailedStatementLeavesNoValueInTheLog(t *testing.T) {
	const canary = "plain-looking-canary"
	open := func(cfg *gorm.Config) *gorm.DB {
		gdb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "x.db")), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeGorm(gdb) })
		return gdb
	}

	var buf bytes.Buffer
	if err := open(appGormConfig(&buf)).Exec("INSERT INTO no_such_table VALUES (?)", canary).Error; err == nil {
		t.Fatal("the statement must fail")
	}
	if got := buf.String(); strings.Contains(got, canary) || !strings.Contains(got, "no_such_table") {
		t.Errorf("log of a failed statement = %q; want the statement without its value", got)
	}

	// gorm falls back to logger.Default, which took os.Stdout when it was made.
	var printed bytes.Buffer
	standard := logger.Default
	logger.Default = logger.New(log.New(&printed, "", 0), logger.Config{LogLevel: logger.Warn})
	t.Cleanup(func() { logger.Default = standard })
	if err := open(adminGormConfig()).Exec("UPDATE no_such_table SET word = '" + canary + "'").Error; err == nil {
		t.Fatal("the statement must fail")
	}
	if printed.Len() != 0 {
		t.Errorf("an admin statement was logged: %q", printed.String())
	}
}
