package logbuf

import (
	"log/slog"
	"testing"
)

func TestBufferRingAndFilter(t *testing.T) {
	buf := New(3)
	logger := slog.New(buf.Wrap(nil))

	logger.Info("first message", "account", "qq")
	logger.Warn("second warning", "account", "126")
	logger.Error("third error", "err", "timeout")
	logger.Info("fourth message", "account", "icloud")

	all := buf.List("", "", 10)
	if len(all) != 3 {
		t.Fatalf("expected ring capacity 3, got %d", len(all))
	}
	if all[0].Msg != "fourth message" || all[2].Msg != "second warning" {
		t.Fatalf("unexpected order: %+v", all)
	}

	warns := buf.List("WARN", "", 10)
	if len(warns) != 2 {
		t.Fatalf("expected WARN+ERROR=2 entries, got %d", len(warns))
	}

	filtered := buf.List("", "126", 10)
	if len(filtered) != 1 || filtered[0].Attrs["account"] != "126" {
		t.Fatalf("expected attr query match for 126, got %+v", filtered)
	}
}
