// tmconfig 读取配置文件并启动 tmlog 的示例。
//
// 运行：go run ./example/tmconfig -f example/tmconfig/tmlog.conf
package main

import (
	"flag"
	"fmt"
	"os"

	tmlog "github.com/heiyeluren/go-tmlog"
	"github.com/heiyeluren/go-tmlog/tmconfig"
)

func main() {
	f := flag.String("f", "", "config file, e.g. example/tmconfig/tmlog.conf")
	flag.Parse()
	if *f == "" {
		fmt.Fprintln(os.Stderr, "usage: tmconfig -f example/tmconfig/tmlog.conf")
		os.Exit(2)
	}
	conf := tmconfig.NewConfig()
	if err := conf.Load(*f); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("log_level =", conf.GetInt("log_level"))

	if err := tmlog.Log_Start(conf.GetAll()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer tmlog.Log_Close()
	tmlog.NewLogger("").Notice("started from config file")
}
