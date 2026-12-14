package reverse

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tunnelctl/internal/config"
)

func TestVerifiedService(t *testing.T) {
	key := "ssh-ed25519 TEST"
	for _, output := range []string{"", "# banner\n", "host ssh-ed25519 WRONG", "host ssh-ed25519 TEST\nhost ssh-ed25519 WRONG"} {
		if matchService(output, key) == nil {
			t.Fatal("ошибочно подтверждена служба")
		}
	}
	if matchService("# banner\n[127.0.0.1]:2222 "+key+"\n", key) != nil {
		t.Fatal("не принят ожидаемый ключ")
	}
}

func TestArguments(t *testing.T) {
	args := sshArgs(config.Profile{User: "test", Key: "key file"}, config.PeerRoute{Host: "vps.example", Port: 2222, ForwardPort: 22022}, 22, 30000, "trusted file")
	joined := " " + strings.Join(args, " ") + " "
	for _, arg := range []string{" -F none ", " -N ", " -T ", " StrictHostKeyChecking=yes ", " ExitOnForwardFailure=yes ", " BatchMode=yes ", " -R 127.0.0.1:22022:127.0.0.1:22 ", " -L 127.0.0.1:30000:127.0.0.1:22022 "} {
		if !strings.Contains(joined, arg) {
			t.Fatal(arg)
		}
	}
	if strings.Contains(joined, " -f ") {
		t.Fatal("нельзя скрывать дочерний процесс")
	}
}

func TestWatchIsolatesRoutes(t *testing.T) {
	for _, limit := range []int{0, 1, 2} {
		cfg := config.DefaultConfig()
		key := "ssh-ed25519 " + base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"+strings.Repeat("x", 32)))
		task := config.ReverseTask{Name: "node", LocalPort: 22, Group: "auto", ServiceKey: key, Ports: map[string]int{"a": 22022, "b": 23022}, Active: limit}
		cfg.Groups = []config.Group{{Name: "auto", Profiles: []string{"a", "b"}}}
		for _, id := range []string{"a", "b"} {
			cfg.Profiles = append(cfg.Profiles, config.Profile{Name: id, User: "test", Host: id + ".example", HostKey: key, Port: 22})
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		var a, b atomic.Int32
		run := func(ctx context.Context, p config.Profile, _ config.PeerRoute, _ config.ReverseTask, ready func()) error {
			if p.Name == "a" {
				if a.Add(1) == 1 {
					return errors.New("обрыв")
				}
			} else {
				b.Add(1)
			}
			ready()
			<-ctx.Done()
			return nil
		}
		report := func(s string) {
			if strings.Contains(s, "b — ключ службы проверен") && (limit == 1 || strings.Contains(s, "a — ключ службы проверен")) {
				cancel()
			}
		}
		err := watch(ctx, cfg, task, report, run, time.Millisecond)
		cancelled := ctx.Err() == context.Canceled
		cancel()
		if err != nil || !cancelled || b.Load() != 1 || a.Load() != map[bool]int32{true: 1, false: 2}[limit == 1] {
			t.Fatal(limit, err, a.Load(), b.Load())
		}
	}
}
