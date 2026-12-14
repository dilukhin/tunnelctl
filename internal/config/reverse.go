package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// ReverseTask использует порядок исходной группы. Ноль означает все пути.
type ReverseTask struct {
	Name       string         `json:"name"`
	Group      string         `json:"group"`
	LocalPort  int            `json:"local_port"`
	ServiceKey string         `json:"service_key"`
	Ports      map[string]int `json:"ports"`
	Active     int            `json:"active,omitempty"`
}

// PeerRoute — публичное подмножество данных. Данные входа сюда не входят.
type PeerRoute struct {
	ID          string `json:"id"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	ForwardHost string `json:"forward_host"`
	ForwardPort int    `json:"forward_port"`
	SHA256      string `json:"sha256"`
}

var reverseID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
var hostLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var sshUser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func ValidReverseID(s string) bool { return reverseID.MatchString(s) }

func canonicalHost(name string) string {
	if addr, err := netip.ParseAddr(name); err == nil && addr.Zone() == "" && !addr.Is4In6() {
		return addr.String()
	}
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	if len(name) > 253 {
		return ""
	}
	for _, s := range strings.Split(name, ".") {
		if !hostLabel.MatchString(s) {
			return ""
		}
	}
	return name
}

// Fingerprint читает открытый ключ OpenSSH без комментариев и опций.
func Fingerprint(key string) (string, error) {
	invalid := errors.New("нужен открытый ключ SSH в формате «тип base64»")
	typ, value, ok := strings.Cut(key, " ")
	if !ok || len(value) > 16384 || strings.ContainsAny(value, "\r\n\t ") {
		return "", invalid
	}
	switch typ {
	case "ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521":
	default:
		return "", invalid
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || len(raw) <= len(typ)+4 || int(binary.BigEndian.Uint32(raw)) != len(typ) || string(raw[4:4+len(typ)]) != typ {
		return "", invalid
	}
	if typ == "ssh-ed25519" && (len(raw) != 51 || binary.BigEndian.Uint32(raw[15:]) != 32) {
		return "", invalid
	}
	digest := sha256.Sum256(raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(digest[:]), nil
}

func (c Config) ReverseByName(name string) (ReverseTask, error) {
	for _, task := range c.Reverse {
		if task.Name == name {
			return task, nil
		}
	}
	return ReverseTask{}, errors.New("обратная задача не найдена")
}

func (c Config) Routes(task ReverseTask) ([]PeerRoute, error) {
	group, ok := c.ResolveGroup(task.Group)
	if task.Group == "" || !ok || len(group.Profiles) < 1 || len(group.Profiles) > 32 || len(group.Profiles) != len(task.Ports) ||
		task.Active < 0 || task.Active > len(group.Profiles) {
		return nil, errors.New("проверьте группу, число активных путей и назначения портов")
	}
	routes := make([]PeerRoute, 0, len(group.Profiles))
	seen := map[string]bool{}
	for _, name := range group.Profiles {
		p, ok := c.ProfileByName(name)
		port := task.Ports[name]
		host := canonicalHost(p.Host)
		fp, err := Fingerprint(p.HostKey)
		if !ok || !ValidReverseID(name) || host == "" || !sshUser.MatchString(p.User) || p.Port < 1 || p.Port > 65535 || port < 1 || port > 65535 || err != nil {
			return nil, errors.New("некорректный профиль, открытый ключ или порт обратного маршрута")
		}
		addr := fmt.Sprintf("[%s]:%d", host, p.Port)
		if seen[addr] {
			return nil, errors.New("повтор SSH-адреса в группе")
		}
		seen[addr] = true
		routes = append(routes, PeerRoute{name, host, p.Port, "127.0.0.1", port, fp})
	}
	return routes, nil
}

func (c Config) validateReverse() error {
	names, ports := map[string]bool{}, map[string]bool{}
	for _, task := range c.Reverse {
		if !ValidReverseID(task.Name) || names[task.Name] || task.LocalPort < 1 || task.LocalPort > 65535 {
			return errors.New("некорректное имя обратной задачи или порт местной службы")
		}
		if _, err := Fingerprint(task.ServiceKey); err != nil {
			return err
		}
		names[task.Name] = true
		routes, err := c.Routes(task)
		if err != nil {
			return err
		}
		for _, route := range routes {
			k := fmt.Sprintf("[%s]:%d", route.Host, route.ForwardPort)
			if ports[k] {
				return errors.New("конфликт обратных портов на одном посреднике")
			}
			ports[k] = true
		}
	}
	return nil
}
