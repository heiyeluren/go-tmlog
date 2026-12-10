package tmconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConf(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// T-CONF-10 / 14
func TestLoadAndInclude(t *testing.T) {
	dir := t.TempDir()
	writeConf(t, dir, "sub.conf", "b = 2\nlist = 1, 2 ,x, 3\n")
	p := writeConf(t, dir, "main.conf", "# comment\r\na = 1\n\ninclude\tsub.conf\nurl = http://h/?x=1&y=2\nb = 3\n")
	c := NewConfig()
	if err := c.Load(p); err != nil {
		t.Fatal(err)
	}
	if c.GetInt("a") != 1 || c.GetInt("b") != 3 || c.Get("url") != "http://h/?x=1&y=2" {
		t.Fatalf("%v", c.GetAll())
	}
	if got := c.GetSliceInt("list", ","); len(got) != 3 || got[2] != 3 {
		t.Fatalf("slice int %v", got)
	}
	if _, ok := c.Lookup("missing"); ok || c.GetInt64("missing") != 0 {
		t.Fatal("missing key")
	}
}

// T-CONF-11
func TestIncludeCycle(t *testing.T) {
	dir := t.TempDir()
	writeConf(t, dir, "a.conf", "include b.conf\n")
	writeConf(t, dir, "b.conf", "include a.conf\n")
	err := NewConfig().Load(filepath.Join(dir, "a.conf"))
	if err == nil || !strings.Contains(err.Error(), "include cycle") {
		t.Fatalf("err = %v", err)
	}
}

// T-CONF-12
func TestSyntaxErrorHasLocation(t *testing.T) {
	dir := t.TempDir()
	p := writeConf(t, dir, "bad.conf", "a = 1\nthis is wrong\n")
	err := NewConfig().Load(p)
	if err == nil || !strings.Contains(err.Error(), "bad.conf:2") {
		t.Fatalf("err = %v", err)
	}
	if err := NewConfig().Load(filepath.Join(dir, "nope.conf")); err == nil {
		t.Fatal("missing file")
	}
}

// T-CONF-13
func TestGetAllIsCopy(t *testing.T) {
	dir := t.TempDir()
	c := NewConfig()
	c.Load(writeConf(t, dir, "x.conf", "a = 1\n"))
	m := c.GetAll()
	m["a"] = "changed"
	if c.Get("a") != "1" {
		t.Fatal("GetAll leaked internal map")
	}
}
