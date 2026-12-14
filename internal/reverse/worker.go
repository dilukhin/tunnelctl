package reverse

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"tunnelctl/internal/config"
)

// Не передаём конфигурацию SSH пользователя процессу обратного доступа.
// Пробный -L возвращается к тому же порту -R через проверенный VPS.
func sshArgs(p config.Profile, r config.PeerRoute, local, probe int, known string) []string {
	args := []string{"-F", "none", "-N", "-T", "-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes",
		"-o", "StrictHostKeyChecking=yes", "-o", "GlobalKnownHostsFile=none", "-o", "UpdateHostKeys=no",
		"-o", "HostKeyAlias=reverse-peer", "-o", `UserKnownHostsFile="` + filepath.ToSlash(known) + `"`,
		"-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=2",
		"-o", "ForwardAgent=no", "-o", "ControlMaster=no", "-p", strconv.Itoa(r.Port),
		"-R", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", r.ForwardPort, local),
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", probe, r.ForwardPort)}
	if p.Key != "" {
		args = append(args, "-o", "IdentitiesOnly=yes", "-i", p.Key)
	}
	return append(args, "-l", p.User, r.Host)
}

func verifyService(ctx context.Context, port int, expected string) error {
	typ, _, _ := strings.Cut(expected, " ")
	algorithm := map[string]string{"ssh-ed25519": "ed25519", "ssh-rsa": "rsa"}[typ]
	if algorithm == "" {
		algorithm = "ecdsa"
	}
	timed, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(timed, "ssh-keyscan", "-T", "4", "-t", algorithm, "-p", strconv.Itoa(port), "127.0.0.1")
	output, err := cmd.Output()
	if err != nil || len(output) == 0 {
		return errors.New("служба SSH не ответила")
	}
	return matchService(string(output), expected)
}

func matchService(output, expected string) error {
	matched := false
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[1]+" "+fields[2] != expected {
			return errors.New("ключ службы SSH не совпал")
		}
		matched = true
	}
	if !matched {
		return errors.New("служба SSH не предъявила ключ")
	}
	return nil
}

// Сохраняется только вид ошибки. Сам вывод ssh может содержать адреса и пути.
type diagnostic struct{ reason string }

func (d *diagnostic) Write(b []byte) (int, error) {
	s := string(b)
	switch {
	case strings.Contains(s, "Host key verification failed"):
		d.reason = "ключ посредника не подтверждён"
	case strings.Contains(s, "Permission denied"):
		d.reason = "отказ во входе на посредник"
	case strings.Contains(s, "remote port forwarding failed"):
		d.reason = "обратный порт занят или запрещён"
	case strings.Contains(s, "administratively prohibited"):
		d.reason = "проверочный проброс запрещён"
	}
	return len(b), nil
}

func runPath(ctx context.Context, p config.Profile, r config.PeerRoute, task config.ReverseTask, ready func()) error {
	if err := verifyService(ctx, task.LocalPort, task.ServiceKey); err != nil {
		return err
	}
	known, err := os.CreateTemp("", "tunnelctl-host-*")
	if err != nil {
		return errors.New("недоступен временный каталог")
	}
	defer os.Remove(known.Name())
	_, err = fmt.Fprintln(known, "reverse-peer", p.HostKey)
	if closeErr := known.Close(); err != nil || closeErr != nil || strings.ContainsAny(known.Name(), "\r\n\"%$") {
		return errors.New("не удалось подготовить проверку ключа")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("недоступен местный порт проверки")
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	child, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(child, "ssh", sshArgs(p, r, task.LocalPort, port, known.Name())...)
	diag := &diagnostic{}
	cmd.Stderr = diag
	if err = cmd.Start(); err != nil {
		return errors.New("не удалось запустить ssh")
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	defer func() { stop(); <-done }()
	deadline := time.Now().Add(20 * time.Second)
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	healthy := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
			if diag.reason != "" {
				return errors.New(diag.reason)
			}
			return errors.New("соединение с посредником завершилось")
		case <-timer.C:
			err := verifyService(ctx, port, task.ServiceKey)
			if err != nil {
				if healthy || time.Now().After(deadline) {
					return err
				}
				timer.Reset(time.Second)
				continue
			}
			if !healthy {
				ready()
				healthy = true
			}
			timer.Reset(15 * time.Second)
		}
	}
}

type pathRunner func(context.Context, config.Profile, config.PeerRoute, config.ReverseTask, func()) error
type event struct {
	index int
	ready bool
	err   error
}

func Watch(ctx context.Context, cfg config.Config, task config.ReverseTask, report func(string)) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	for _, binary := range []string{"ssh", "ssh-keyscan"} {
		if _, err := exec.LookPath(binary); err != nil {
			return fmt.Errorf("не найден %s", binary)
		}
	}
	return watch(ctx, cfg, task, report, runPath, time.Second)
}

func watch(ctx context.Context, cfg config.Config, task config.ReverseTask, report func(string), run pathRunner, unit time.Duration) error {
	routes, err := cfg.Routes(task)
	if err != nil {
		return err
	}
	limit := task.Active
	if limit == 0 {
		limit = len(routes)
	}
	type state struct {
		running bool
		status  string
		retry   time.Time
		delay   time.Duration
	}
	states := make([]state, len(routes))
	events := make(chan event, 2*len(routes))
	var wg sync.WaitGroup
	defer wg.Wait()
	running := 0
	tick := time.NewTicker(unit)
	defer tick.Stop()
	previous := ""
	for ctx.Err() == nil {
		labels := make([]string, len(routes))
		for i, r := range routes {
			s := &states[i]
			if !s.running && running < limit && !time.Now().Before(s.retry) {
				p, _ := cfg.ProfileByName(r.ID)
				s.running = true
				running++
				s.status = "запуск"
				wg.Add(1)
				go func() {
					defer wg.Done()
					err := run(ctx, p, r, task, func() { events <- event{index: i, ready: true} })
					events <- event{index: i, err: err}
				}()
			}
			status := s.status
			if status == "" {
				status = "резерв"
			}
			labels[i] = r.ID + " — " + status
		}
		if current := strings.Join(labels, ", "); current != previous {
			report(current)
			previous = current
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case e := <-events:
			s := &states[e.index]
			if e.ready {
				s.status = "ключ службы проверен"
				s.delay = 0
				continue
			}
			running--
			s.running = false
			s.status = "соединение потеряно"
			if e.err != nil {
				s.status = e.err.Error()
			}
			s.delay = min(60*unit, max(2*unit, 2*s.delay))
			s.retry = time.Now().Add(s.delay)
		}
	}
	return nil
}
