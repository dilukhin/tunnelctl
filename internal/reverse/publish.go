// Package reverse публикует только явно разрешённые маршруты текущего пользователя.
package reverse

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"tunnelctl/internal/config"
)

const FileName = ".tunnelctl-peer-routes-v1.json"

// Publish заменяет объявление одним переименованием в исходном каталоге SFTP.
func Publish(home string, routes []config.PeerRoute) error {
	if len(routes) > 32 {
		return errors.New("слишком много обратных маршрутов")
	}
	if routes == nil {
		routes = []config.PeerRoute{}
	}
	data, err := json.Marshal(struct {
		Version int                `json:"version"`
		Routes  []config.PeerRoute `json:"routes"`
	}{1, routes})
	if err != nil || len(data) > 65536 {
		return errors.New("невозможно сформировать объявление маршрутов")
	}
	f, err := os.CreateTemp(home, ".routes-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(home, FileName))
}
