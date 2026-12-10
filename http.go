package tmlog

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// LevelHandler 返回一个 HTTP 处理器，用于运行时查看和修改级别：
//
//	GET              → {"level":"FATAL|WARNING|NOTICE","mask":7,"modules":{"db":"DEBUG"}}
//	PUT ?level=...   修改 Core 级别；body {"level":"31"} 或纯文本 "debug" 亦可
//	PUT ?module=db&level=debug   修改模块级别；level=inherit 恢复沿用 Core 级别
//
// 建议只挂在内网管理端口上。
func (c *Core) LevelHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
		case http.MethodPut, http.MethodPost:
			v := r.URL.Query().Get("level")
			if v == "" {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
				var req struct {
					Level  string `json:"level"`
					Module string `json:"module"`
				}
				if json.Unmarshal(body, &req) == nil && req.Level != "" {
					v = req.Level
					if req.Module != "" && r.URL.Query().Get("module") == "" {
						q := r.URL.Query()
						q.Set("module", req.Module)
						r.URL.RawQuery = q.Encode()
					}
				} else {
					v = strings.TrimSpace(string(body))
				}
			}
			module := r.URL.Query().Get("module")
			if module != "" && strings.EqualFold(v, "inherit") {
				c.ResetModuleLevel(module)
				break
			}
			lv, err := ParseLevel(v)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
				return
			}
			if module != "" {
				c.SetModuleLevel(module, lv)
			} else {
				c.SetLevel(lv)
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		lv := c.Level()
		mods := map[string]string{}
		for n, ml := range c.ModuleLevels() {
			mods[n] = ml.String()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"level": lv.String(), "mask": uint32(lv), "modules": mods})
	})
}
