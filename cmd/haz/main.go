// 用法：go run ./cmd/haz [-grant ops] [-entry name] program.haz [参数…]
// 参数能按 Haz 字面量解析的就按字面量（42、[1 2]、'x），否则当作字符串。

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"hazdemo/haz"
)

func main() {
	grant := flag.String("grant", "", "授予的操作，逗号分隔，如 http/*,db/save；留空则授予 import: 中的全部命名空间")
	entry := flag.String("entry", "main", "入口名")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法：haz [-grant ops] [-entry name] program.haz [参数…]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}

	// 示例宿主操作；嵌入使用时替换成自己的注册。必须在 Load 之前注册。
	haz.Register("log/info", haz.Write, func(ctx context.Context, a *haz.Table) (any, error) {
		parts := make([]string, a.Len())
		for i := range parts {
			if s, ok := a.At(i).(string); ok {
				parts[i] = s
			} else {
				parts[i] = haz.Show(a.At(i))
			}
		}
		fmt.Fprintln(os.Stderr, strings.Join(parts, " "))
		return nil, nil
	})
	haz.Register("env/get", haz.Read, func(ctx context.Context, a *haz.Table) (any, error) {
		name, ok := a.At(0).(string)
		if !ok {
			return nil, fmt.Errorf("env/get 需要 string")
		}
		v, found := os.LookupEnv(name)
		if !found {
			return nil, fmt.Errorf("环境变量 %s 未设置", name)
		}
		return v, nil
	}).Parallel()

	src, err := os.ReadFile(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "haz:", err)
		os.Exit(2)
	}
	m, err := haz.Load(string(src))
	if err != nil {
		fmt.Fprintln(os.Stderr, "haz: 加载失败：", err)
		os.Exit(2)
	}

	var grants []string
	if *grant == "" {
		for _, ns := range m.Imports() {
			grants = append(grants, ns+"/*")
		}
	} else {
		for _, g := range strings.Split(*grant, ",") {
			grants = append(grants, strings.TrimSpace(g))
		}
	}

	var args []any
	for _, s := range flag.Args()[1:] {
		if v, err := haz.ParseValue(s); err == nil {
			args = append(args, v)
		} else {
			args = append(args, s)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	r := m.Run(*entry, haz.Options{Grant: grants, Ctx: ctx}, args...)
	fmt.Println(haz.Show(r.Table()))
	if !r.OK {
		os.Exit(1)
	}
}
