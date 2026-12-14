package reverse

import (
	"os"
	"path/filepath"
	"testing"
	"tunnelctl/internal/config"
)

func TestPublish(t *testing.T) {
	dir := t.TempDir()
	read := func() string {
		b, err := os.ReadFile(filepath.Join(dir, FileName))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	r := config.PeerRoute{ID: "b", Host: "b.example", Port: 22, ForwardHost: "127.0.0.1", ForwardPort: 22022, SHA256: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
	if err := Publish(dir, []config.PeerRoute{r}); err != nil {
		t.Fatal(err)
	}
	expected := `{"version":1,"routes":[{"id":"b","host":"b.example","port":22,"forward_host":"127.0.0.1","forward_port":22022,"sha256":"SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}]}`
	if read() != expected {
		t.Fatal("нарушен формат v1")
	}
	if Publish(dir, make([]config.PeerRoute, 33)) == nil || read() != expected {
		t.Fatal("утрачено предыдущее объявление")
	}
	if Publish(dir, nil) != nil || read() != `{"version":1,"routes":[]}` {
		t.Fatal("ошибка очистки")
	}
}
