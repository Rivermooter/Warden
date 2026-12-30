package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"
)

// Docker 在一个 Docker 容器里执行命令、读写文件，通过 docker 命令行。
//
// 容器一直开着（sleep infinity），每次执行用 docker exec。容器没有时按 Image 建一个，
// 停了就启动它。命令在容器里外面套一层 timeout，超时后容器里的进程也会被杀掉。
// Image 建议用 Rivermooter/Hold 的镜像。
type Docker struct {
	Container      string        // 容器名，必填
	Image          string        // 容器不存在时用它建；为空则要求容器已经存在
	Workdir        string        // 容器里的工作目录，默认 /workspace
	RunArgs        []string      // 建容器时额外的 docker run 参数，比如 --memory 2g --network none
	Binary         string        // docker 命令，默认 docker（也可以是 podman）
	DefaultTimeout time.Duration // 默认 2 分钟
}

func (d *Docker) bin() string {
	if d.Binary == "" {
		return "docker"
	}
	return d.Binary
}

func (d *Docker) workdir() string {
	if d.Workdir == "" {
		return "/workspace"
	}
	return d.Workdir
}

func (d *Docker) path(p string) string {
	if p == "" {
		return d.workdir()
	}
	if path.IsAbs(p) {
		return path.Clean(p)
	}
	return path.Join(d.workdir(), p)
}

// docker 跑一次 docker 命令，返回 stdout；出错时把 stderr 放进错误。
func (d *Docker) docker(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, d.bin(), args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("%s %s: %w: %s", d.bin(), args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// Ensure 确保容器在跑：没有就建，停了就启动。
func (d *Docker) Ensure(ctx context.Context) error {
	if d.Container == "" {
		return errors.New("sandbox: docker 没有填容器名")
	}
	out, err := d.docker(ctx, nil, "inspect", "-f", "{{.State.Running}}", d.Container)
	switch {
	case err == nil && strings.TrimSpace(string(out)) == "true":
		return nil
	case err == nil:
		_, err = d.docker(ctx, nil, "start", d.Container)
		return err
	case d.Image == "":
		return fmt.Errorf("sandbox: 容器 %s 不存在，也没有配置镜像: %w", d.Container, err)
	}
	args := []string{"run", "-d", "--name", d.Container, "--restart", "unless-stopped", "-w", d.workdir()}
	args = append(args, d.RunArgs...)
	args = append(args, d.Image, "sleep", "infinity")
	if _, err := d.docker(ctx, nil, args...); err != nil {
		return err
	}
	_, err = d.docker(ctx, nil, "exec", d.Container, "mkdir", "-p", d.workdir())
	return err
}

func (d *Docker) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	if len(req.Command) == 0 {
		return ExecResult{}, errors.New("sandbox: 命令为空")
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = d.DefaultTimeout
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	dir := d.path(req.Dir)
	args := []string{"exec", "-i", "-w", dir}
	for _, e := range req.Env {
		args = append(args, "-e", e)
	}
	secs := strconv.Itoa(int((timeout + time.Second - 1) / time.Second))
	// 先建工作目录，再在容器里用 timeout 包住命令，超时连同子进程一起杀
	args = append(args, d.Container, "sh", "-c", `mkdir -p "$0" && cd "$0" && exec timeout -k 5 "$@"`, dir, secs)
	args = append(args, req.Command...)
	// 外层再留一点余量，防止 docker 命令本身卡住
	cctx, cancel := context.WithTimeout(ctx, timeout+30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, d.bin(), args...)
	cmd.Stdin = bytes.NewReader(req.Stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	res := ExecResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	case ctx.Err() != nil:
		return res, ctx.Err()
	default:
		return res, err
	}
	if res.ExitCode == 124 || res.ExitCode == 137 || cctx.Err() == context.DeadlineExceeded {
		res.TimedOut, res.ExitCode = true, -1
	}
	return res, nil
}

func (d *Docker) ReadFile(ctx context.Context, p string) ([]byte, error) {
	return d.docker(ctx, nil, "exec", d.Container, "cat", "--", d.path(p))
}

func (d *Docker) WriteFile(ctx context.Context, p string, data []byte) error {
	_, err := d.docker(ctx, data, "exec", "-i", d.Container, "sh", "-c", `mkdir -p "$(dirname "$0")" && cat > "$0"`, d.path(p))
	return err
}
