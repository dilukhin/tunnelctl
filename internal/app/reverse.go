package app

import (
	"errors"
	"fmt"
	"os"

	"tunnelctl/internal/config"
	"tunnelctl/internal/reverse"
)

func cmdReverse(args []string) error {
	if len(args) == 1 && args[0] == "clear" {
		return publishRoutes(nil)
	}
	if len(args) < 2 || args[0] != "publish" || !config.ValidReverseID(args[1]) {
		return errors.New("использование: tunnelctl reverse publish ИМЯ [--config ПУТЬ] или reverse clear")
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
	return publishRoutes(routes)
}

func publishRoutes(routes []config.PeerRoute) error {
	home, err := os.UserHomeDir()
	if err != nil || reverse.Publish(home, routes) != nil {
		return errors.New("не удалось обновить список в домашнем каталоге")
	}
	fmt.Printf("Опубликовано маршрутов: %d. Доступность не проверялась.\n", len(routes))
	return nil
}
