package config

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func testReverse() Config {
	pub := "ssh-ed25519 " + base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"+strings.Repeat("x", 32)))
	cfg := DefaultConfig()
	cfg.Profiles = []Profile{{Name: "a", Host: "A.EXAMPLE.", Port: 22, User: "test", HostKey: pub}, {Name: "b", Host: "2001:db8::1", Port: 2222, User: "test", HostKey: pub}}
	cfg.Groups = []Group{{Name: "auto", Profiles: []string{"b", "a"}}}
	cfg.Reverse = []ReverseTask{{Name: "alpha", LocalPort: 22, Group: "auto", ServiceKey: pub, Ports: map[string]int{"a": 22022, "b": 23022}}}
	return cfg
}

func TestReverseGroup(t *testing.T) {
	c := testReverse()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err = json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if err = cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	task, err := cfg.ReverseByName("alpha")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := cfg.Routes(task)
	if err != nil || len(routes) != 2 || routes[0].ID != "b" || routes[0].ForwardPort != 23022 || routes[1].Host != "a.example" || len(routes[0].SHA256) != 50 {
		t.Fatal(routes, err)
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.Reverse[0].Group = "missing" },
		func(c *Config) { c.Reverse[0].Active = 3 },
		func(c *Config) { c.Reverse[0].Ports["a"] = 0 },
		func(c *Config) { c.Profiles[0].Host = "-bad" },
		func(c *Config) { c.Profiles[0].HostKey += "\nextra" },
		func(c *Config) { c.Profiles[0].User = "-bad" },
		func(c *Config) { c.Profiles[1].Host = "a.example"; c.Profiles[1].Port = 22 },
		func(c *Config) { more := c.Reverse[0]; more.Name = "beta"; c.Reverse = append(c.Reverse, more) },
	} {
		bad := testReverse()
		change(&bad)
		if bad.Validate() == nil {
			t.Fatal("принята некорректная группа")
		}
	}
}

func TestLegacyCannotEnableReverse(t *testing.T) {
	for _, version := range []string{"0", "1"} {
		var c Config
		err := json.Unmarshal([]byte(`{"version":`+version+`,"reverse":[{"name":"old"}],"profiles":[{"name":"a","host_key":"old"}]}`), &c)
		if err != nil || len(c.Reverse) != 0 || len(c.Profiles) != 1 || c.Profiles[0].HostKey != "" {
			t.Fatal(err)
		}
	}
}
