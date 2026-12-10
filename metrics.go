package tmlog

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// MetricsHandler 以 Prometheus 文本格式（无第三方依赖）输出日志库自身的指标：
//
//	tmlog_lines_total、tmlog_bytes_total、tmlog_dropped_total、tmlog_lost_total、
//	tmlog_write_errors_total、tmlog_flushes_total、tmlog_rotations_total、tmlog_recovered_total
//	（均带 output 标签），tmlog_sampled_total（带 level 标签），tmlog_level_mask。
//
// 建议对 tmlog_dropped_total / tmlog_lost_total / tmlog_write_errors_total 的增长配置告警。
func (c *Core) MetricsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		c.WriteMetrics(w)
	})
}

// WriteMetrics 把指标以 Prometheus 文本格式写入 w。
func (c *Core) WriteMetrics(w io.Writer) {
	stats := c.Stats()
	type metric struct {
		name, help string
		val        func(OutputStats) uint64
	}
	metrics := []metric{
		{"tmlog_lines_total", "Log lines accepted by the output.", func(s OutputStats) uint64 { return s.Lines }},
		{"tmlog_bytes_total", "Log bytes accepted by the output.", func(s OutputStats) uint64 { return s.Bytes }},
		{"tmlog_dropped_total", "Log lines dropped because the buffer was full or the core was closed.", func(s OutputStats) uint64 { return s.Dropped }},
		{"tmlog_lost_total", "Log lines lost after write retries failed.", func(s OutputStats) uint64 { return s.Lost }},
		{"tmlog_write_errors_total", "Write failures after retries.", func(s OutputStats) uint64 { return s.WriteErrors }},
		{"tmlog_flushes_total", "Batch writes to the underlying writer.", func(s OutputStats) uint64 { return s.Flushes }},
		{"tmlog_rotations_total", "File rotations.", func(s OutputStats) uint64 { return s.Rotations }},
		{"tmlog_recovered_total", "Log lines recovered from the crash-safe buffer at startup.", func(s OutputStats) uint64 { return s.Recovered }},
	}
	for _, m := range metrics {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", m.name, m.help, m.name)
		for _, s := range stats {
			fmt.Fprintf(w, "%s{output=\"%s\"} %d\n", m.name, promLabel(s.Name), m.val(s))
		}
	}
	fmt.Fprintf(w, "# HELP tmlog_sampled_total Log lines dropped by sampling.\n# TYPE tmlog_sampled_total counter\n")
	sampled := c.Sampled()
	for i := 0; i < numLevels; i++ {
		lv := Level(1) << i
		fmt.Fprintf(w, "tmlog_sampled_total{level=\"%s\"} %d\n", levelLowerNames[i], sampled[lv])
	}
	fmt.Fprintf(w, "# HELP tmlog_level_mask Current level mask (fatal=1 warning=2 notice=4 trace=8 debug=16).\n# TYPE tmlog_level_mask gauge\n")
	fmt.Fprintf(w, "tmlog_level_mask %d\n", uint32(c.Level()))
	mods := c.ModuleLevels()
	names := make([]string, 0, len(mods))
	for n := range mods {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > 0 {
		fmt.Fprintf(w, "# HELP tmlog_module_level_mask Level mask overridden per module.\n# TYPE tmlog_module_level_mask gauge\n")
		for _, n := range names {
			fmt.Fprintf(w, "tmlog_module_level_mask{module=\"%s\"} %d\n", promLabel(n), uint32(mods[n]))
		}
	}
}

var promEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func promLabel(s string) string { return promEscaper.Replace(s) }
