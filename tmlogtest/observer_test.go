package tmlogtest

import (
	"errors"
	"testing"

	tmlog "github.com/heiyeluren/go-tmlog"
)

func TestObserver(t *testing.T) {
	core, obs := New(tmlog.Config{Level: tmlog.LevelFatal | tmlog.LevelWarning | tmlog.LevelNotice,
		Redact: &tmlog.RedactConfig{Keys: map[string]tmlog.Masker{"token": nil}}})
	l := core.Logger("trace-1").Named("order")
	l.Noticew("order created", tmlog.Int("id", 7), tmlog.String("token", "secret"))
	l.Warningw("slow", tmlog.Err(errors.New("timeout")))
	l.Debug("hidden")
	if obs.Len() != 2 {
		t.Fatalf("len = %d", obs.Len())
	}
	e := obs.FilterMessage("order created")
	if e.Len() != 1 || e[0].Level != "NOTICE" || e[0].TraceID != "trace-1" || e[0].Fields["logger"] != "order" {
		t.Fatalf("%+v", e)
	}
	if obs.FilterField("id", 7).Len() != 1 || obs.FilterField("token", "******").Len() != 1 {
		t.Fatalf("field filter: %+v", obs.All())
	}
	if obs.FilterLevel("warning").FilterField("error", "timeout").Len() != 1 {
		t.Fatal("level filter")
	}
	if obs.All().FilterMessageContains("order").Len() != 1 {
		t.Fatal("contains filter")
	}
	obs.Reset()
	if obs.Len() != 0 {
		t.Fatal("reset")
	}
}
