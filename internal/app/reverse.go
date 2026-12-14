package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
	"tunnelctl/internal/supervisor"

	"tunnelctl/internal/config"
	"tunnelctl/internal/reverse"
)

func cmdReverse(args []string) error {
	if len(args) == 1 && args[0] == "clear" {
		return publishRoutes(nil)
	}
	if len(args) < 2 || !config.ValidReverseID(args[1]) {
		return errors.New("использование: tunnelctl reverse start|publish|status|stop|restart ИМЯ [--config ПУТЬ] или reverse clear")
	}
	switch args[0] {
	case "status", "stop", "restart":
		if len(args) != 2 {
			return errors.New("укажите только имя задачи")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		msg, err := supervisor.ReverseRequest(ctx, args[1], args[0])
		if err == nil {
			fmt.Println(msg)
		}
		return err
	case "start", "publish":
	default:
		return errors.New("неизвестное действие обратной задачи")
	}
	path, err := parseOnlyConfig("reverse", args[2:])
	if err != nil {
		return err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return errors.New("не удалось прочитать конфигурацию обратного доступа")
	}
	if err = cfg.Validate(); err != nil {
		return err
	}
	task, err := cfg.ReverseByName(args[1])
	if err != nil {
		return err
	}
	routes, err := cfg.Routes(task)
	if err != nil {
		return err
	}
	if args[0] == "publish" {
		return publishRoutes(routes)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return supervisor.ServeReverse(ctx, task.Name, func(ctx context.Context, report func(string)) error {
		return reverse.Watch(ctx, cfg, task, func(status string) { fmt.Println(status); report(status) })
	})
}

func publishRoutes(routes []config.PeerRoute) error {
	home, err := os.UserHomeDir()
	if err != nil || reverse.Publish(home, routes) != nil {
		return errors.New("не удалось обновить список в домашнем каталоге")
	}
	fmt.Printf("Опубликовано маршрутов: %d. Доступность не проверялась.\n", len(routes))
	return nil
}
