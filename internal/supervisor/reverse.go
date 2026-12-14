package supervisor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"time"

	"tunnelctl/internal/paths"
	"tunnelctl/internal/versioninfo"
)

// Имена отделены от SOCKS и привязаны к каталогу состояния пользователя.
func reverseControl(name string) string {
	id := sha256.Sum256([]byte(paths.StateDir() + "\x00" + name))
	return reverseAddress(fmt.Sprintf("%x", id[:8]))
}

func ReverseRequest(ctx context.Context, name, action string) (string, error) {
	r, err := requestAt(ctx, reverseControl(name), Request{Version: protocolVersion, Action: action, Target: name})
	if err != nil {
		return "", errors.New("управляющий канал обратной задачи недоступен")
	}
	if !r.OK {
		return "", errors.New(r.Error)
	}
	return r.Message, nil
}

// Один владелец задачи. Перезапуск меняет только дочерние соединения.
func ServeReverse(ctx context.Context, name string, run func(context.Context, func(string)) error) error {
	server, err := listenAt(reverseControl(name))
	if err != nil {
		return err
	}
	defer server.Close()
	for {
		worker, cancel := context.WithCancel(ctx)
		updates := make(chan string)
		done := make(chan error, 1)
		go func() {
			done <- run(worker, func(status string) {
				select {
				case updates <- status:
				case <-worker.Done():
				}
			})
		}()
		started := time.Now()
		status := "запуск"
		restart := false
		for !restart {
			select {
			case <-ctx.Done():
				cancel()
				<-done
				return nil
			case err := <-done:
				cancel()
				return err
			case status = <-updates:
			case m, ok := <-server.Requests():
				if !ok {
					cancel()
					<-done
					return errors.New("управляющий канал остановлен")
				}
				if m.Request.Version != protocolVersion || m.Request.Target != name {
					m.Reply(Response{Error: "неверная задача или версия протокола"})
					continue
				}
				switch m.Request.Action {
				case "status":
					m.Reply(Response{OK: true, Message: fmt.Sprintf("%s · %s · %s", name, versioninfo.Current(), status),
						State: &State{Version: protocolVersion, ApplicationVersion: versioninfo.Current(), PID: os.Getpid(), Watch: true, StartedAt: started, OriginalTarget: name, OriginalType: "reverse", Status: status}})
				case "stop", "restart":
					cancel()
					<-done
					restart = m.Request.Action == "restart"
					if !restart {
						m.Reply(Response{OK: true, Message: "Обратная задача остановлена."})
						return nil
					}
					m.Reply(Response{OK: true, Message: "Начат перезапуск обратной задачи."})
				default:
					m.Reply(Response{Error: "неподдерживаемая операция обратной задачи"})
				}
			}
		}
	}
}
