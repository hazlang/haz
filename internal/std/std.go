// Package std 提供 Haz 的标准效应命名空间：fs env io time sys。
// 这些操作属于语言规范，由运行时自带，不需要用户在 Go 里注册。
package std

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"hazdemo/internal/haz"
)

var (
	once  sync.Once
	argv  []string
	inMu  sync.Mutex
	stdin = bufio.NewReader(os.Stdin)
	outMu sync.Mutex
)

// Install 注册全部标准效应。必须在 haz.Load 之前调用，重复调用只生效一次。
// args 是传给 Haz 程序的参数（不含 .haz 文件名）。
func Install(args []string) {
	once.Do(func() {
		argv = append([]string(nil), args...)
		registerFS()
		registerEnv()
		registerIO()
		registerTime()
		registerSys()
	})
}

// ---------- fs ----------

func registerFS() {
	haz.Register("fs/read", haz.Read, func(ctx context.Context, a *haz.Table) (any, error) {
		p, err := argStr(a, 0)
		if err != nil {
			return nil, err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		return string(b), nil
	}).Parallel()

	haz.Register("fs/list", haz.Read, func(ctx context.Context, a *haz.Table) (any, error) {
		p, err := argStr(a, 0)
		if err != nil {
			return nil, err
		}
		es, err := os.ReadDir(p) // 已按文件名排序
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(es))
		for _, e := range es {
			n := e.Name()
			if e.IsDir() {
				n += "/"
			}
			names = append(names, n)
		}
		return names, nil
	}).Parallel()

	haz.Register("fs/write", haz.Write, func(ctx context.Context, a *haz.Table) (any, error) {
		p, err := argStr(a, 0)
		if err != nil {
			return nil, haz.NotStarted(err)
		}
		text, err := argStr(a, 1)
		if err != nil {
			return nil, haz.NotStarted(err)
		}
		app, err := optBool(a, "append", false)
		if err != nil {
			return nil, haz.NotStarted(err)
		}
		flag := os.O_WRONLY | os.O_CREATE
		if app {
			flag |= os.O_APPEND
		} else {
			flag |= os.O_TRUNC
		}
		f, err := os.OpenFile(p, flag, 0o644)
		if err != nil {
			return nil, haz.NotStarted(err) // 打开失败：文件没有被改动
		}
		_, werr := io.WriteString(f, text)
		if err := errors.Join(werr, f.Close()); err != nil {
			return nil, err // 可能已部分写入 → 'unknown
		}
		return int64(len(text)), nil
	})

	haz.Register("fs/remove", haz.Write, func(ctx context.Context, a *haz.Table) (any, error) {
		p, err := argStr(a, 0)
		if err != nil {
			return nil, haz.NotStarted(err)
		}
		if err := os.Remove(p); err != nil {
			return nil, haz.NotStarted(err) // 删除是原子的：失败就是没删
		}
		return nil, nil
	})
}

// ---------- env ----------

func registerEnv() {
	haz.Register("env/get", haz.Read, func(ctx context.Context, a *haz.Table) (any, error) {
		k, err := argStr(a, 0)
		if err != nil {
			return nil, err
		}
		if v, ok := os.LookupEnv(k); ok {
			return v, nil
		}
		return nil, nil // 未设置：ok 为 true，value 为 nil
	}).Parallel()

	haz.Register("env/args", haz.Read, func(ctx context.Context, a *haz.Table) (any, error) {
		return append([]string(nil), argv...), nil
	}).Parallel()
}

// ---------- io ----------

func registerIO() {
	haz.Register("io/print", haz.Write, func(ctx context.Context, a *haz.Table) (any, error) {
		sep, err := optStr(a, "sep", " ")
		if err != nil {
			return nil, haz.NotStarted(err)
		}
		end, err := optStr(a, "end", "\n")
		if err != nil {
			return nil, haz.NotStarted(err)
		}
		parts := make([]string, a.Len())
		for i := range parts {
			parts[i] = display(a.At(i))
		}
		outMu.Lock()
		defer outMu.Unlock()
		if _, err := io.WriteString(os.Stdout, strings.Join(parts, sep)+end); err != nil {
			return nil, err
		}
		return nil, nil
	})

	// 读一行会消耗输入流，顺序有意义，所以按写操作处理，由 R4 保证先后。
	haz.Register("io/read-line", haz.Write, func(ctx context.Context, a *haz.Table) (any, error) {
		inMu.Lock()
		defer inMu.Unlock()
		line, err := stdin.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if line == "" && errors.Is(err, io.EOF) {
			return nil, nil // EOF：value 为 nil
		}
		return strings.TrimRight(line, "\r\n"), nil
	})
}

// ---------- time ----------

func registerTime() {
	haz.Register("time/now", haz.Read, func(ctx context.Context, a *haz.Table) (any, error) {
		return time.Now().UnixMilli(), nil
	}).Parallel()

	haz.Register("time/sleep", haz.Read, func(ctx context.Context, a *haz.Table) (any, error) {
		ms, err := argInt(a, 0)
		if err != nil {
			return nil, err
		}
		if ms < 0 {
			return nil, fmt.Errorf("time/sleep 的毫秒数不能为负：%d", ms)
		}
		t := time.NewTimer(time.Duration(ms) * time.Millisecond)
		defer t.Stop()
		select {
		case <-t.C:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}).Parallel()
}

// ---------- sys ----------

func registerSys() {
	haz.Register("sys/exit", haz.Write, func(ctx context.Context, a *haz.Table) (any, error) {
		var code int64
		if a.At(0) != nil {
			c, err := argInt(a, 0)
			if err != nil {
				return nil, haz.NotStarted(err)
			}
			code = c
		}
		if code < 0 || code > 255 {
			return nil, haz.NotStarted(fmt.Errorf("退出码必须在 0～255 之间：%d", code))
		}
		panic(haz.Halt{Code: int(code)}) // 运行时记为 done，并中止整个执行
	})
}

// ---------- 参数辅助 ----------

func argStr(a *haz.Table, i int) (string, error) {
	switch v := a.At(i).(type) {
	case string:
		return v, nil
	case nil:
		return "", fmt.Errorf("缺少第 %d 个参数（字符串）", i)
	default:
		return "", fmt.Errorf("第 %d 个参数必须是字符串，实际是 %s", i, haz.Show(v))
	}
}

func argInt(a *haz.Table, i int) (int64, error) {
	switch v := a.At(i).(type) {
	case int64:
		return v, nil
	case nil:
		return 0, fmt.Errorf("缺少第 %d 个参数（整数）", i)
	default:
		return 0, fmt.Errorf("第 %d 个参数必须是整数，实际是 %s", i, haz.Show(v))
	}
}

func optStr(a *haz.Table, key, def string) (string, error) {
	switch v := a.Get(key).(type) {
	case nil:
		return def, nil
	case string:
		return v, nil
	default:
		return "", fmt.Errorf("%s: 必须是字符串，实际是 %s", key, haz.Show(v))
	}
}

func optBool(a *haz.Table, key string, def bool) (bool, error) {
	switch v := a.Get(key).(type) {
	case nil:
		return def, nil
	case bool:
		return v, nil
	default:
		return false, fmt.Errorf("%s: 必须是 bool，实际是 %s", key, haz.Show(v))
	}
}

// display：字符串原样输出，其他值用 Haz 字面量形式。
func display(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return haz.Show(v)
}
