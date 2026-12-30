package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Local 在本机的一个目录里执行命令、读写文件。
//
// 它只把路径限制在 Root 之内，并不隔离进程：命令能做本机用户能做的一切。
// 只用于开发和测试，正式运行请用 Docker 或 Instabox 实现。
type Local struct {
	Root           string
	DefaultTimeout time.Duration // 默认 2 分钟
}

// NewLocal 新建一个 Local，Root 不存在就建出来。
func NewLocal(root string) (*Local, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	return &Local{Root: abs, DefaultTimeout: 2 * time.Minute}, nil
}

// resolve 把沙箱里的路径换成本机路径；绝对路径按 Root 为根解释，不允许跳出 Root。
func (l *Local) resolve(p string) (string, error) {
	clean := filepath.Clean("/" + p)
	full := filepath.Join(l.Root, clean)
	rel, err := filepath.Rel(l.Root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("sandbox: 路径 %q 超出了沙箱目录", p)
	}
	return full, nil
}

func (l *Local) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	if len(req.Command) == 0 {
		return ExecResult{}, errors.New("sandbox: 命令为空")
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = l.DefaultTimeout
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	dir, err := l.resolve(req.Dir)
	if err != nil {
		return ExecResult{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ExecResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, req.Command[0], req.Command[1:]...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + l.Root, "LANG=C.UTF-8"}, req.Env...)
	cmd.Stdin = bytes.NewReader(req.Stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	res := ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if ctx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
		res.ExitCode = -1
		return res, nil
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	default:
		return res, err
	}
	return res, nil
}

func (l *Local) ReadFile(_ context.Context, p string) ([]byte, error) {
	full, err := l.resolve(p)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(full)
}

func (l *Local) WriteFile(_ context.Context, p string, data []byte) error {
	full, err := l.resolve(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, data, 0o644)
}
