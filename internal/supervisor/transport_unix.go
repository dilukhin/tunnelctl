//go:build !windows

package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"tunnelctl/internal/paths"
)

type unixServer struct {
	listener *net.UnixListener
	lockFile *os.File
	requests chan controlEnvelope
	done     chan struct{}
	handlers sync.WaitGroup
}

func platformListen() (controlServer, error) {
	return listenAt(paths.ControlPath())
}

func listenAt(path string) (controlServer, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("не удалось ограничить доступ к каталогу управляющего сокета: %w", err)
	}

	lockFile, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("не удалось открыть блокировку управляющего канала: %w", err)
	}
	if err := os.Chmod(path+".lock", 0o600); err != nil {
		_ = lockFile.Close()
		return nil, fmt.Errorf("не удалось ограничить доступ к блокировке управляющего канала: %w", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lockFile.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrAlreadyRunning
		}
		return nil, fmt.Errorf("не удалось захватить блокировку управляющего канала: %w", err)
	}
	releaseLock := func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}

	if _, err := os.Stat(path); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, requestErr := requestAt(ctx, path, Request{Version: protocolVersion, Action: "status"})
		cancel()
		if requestErr == nil {
			releaseLock()
			return nil, ErrAlreadyRunning
		}
		if err := os.Remove(path); err != nil {
			releaseLock()
			return nil, fmt.Errorf("не удалось удалить устаревший управляющий сокет: %w", err)
		}
	} else if !os.IsNotExist(err) {
		releaseLock()
		return nil, err
	}

	addr, err := net.ResolveUnixAddr("unix", path)
	if err != nil {
		releaseLock()
		return nil, err
	}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		releaseLock()
		if errors.Is(err, syscall.EADDRINUSE) {
			return nil, ErrAlreadyRunning
		}
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(path)
		releaseLock()
		return nil, err
	}
	s := &unixServer{listener: listener, lockFile: lockFile, requests: make(chan controlEnvelope), done: make(chan struct{})}
	go s.acceptLoop()
	return s, nil
}

func (s *unixServer) Requests() <-chan controlEnvelope { return s.requests }

func (s *unixServer) Close() error {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	err := s.listener.Close()
	_ = os.Remove(s.listener.Addr().String())
	if s.lockFile != nil {
		_ = syscall.Flock(int(s.lockFile.Fd()), syscall.LOCK_UN)
		_ = s.lockFile.Close()
	}
	return err
}

func (s *unixServer) acceptLoop() {
	// Канал нельзя закрывать, пока обработчик ещё может отправить в него запрос.
	defer func() {
		s.handlers.Wait()
		close(s.requests)
	}()
	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			select {
			case <-s.done:
				return
			default:
				continue
			}
		}
		s.handlers.Add(1)
		go func() {
			defer s.handlers.Done()
			s.handle(conn)
		}()
	}
}

func (s *unixServer) handle(conn *net.UnixConn) {
	defer conn.Close()
	// Сначала ограничиваем чтение запроса. Переключение может ждать ответа SSH
	// дольше обычных команд, поэтому срок ответа задаём после чтения action.
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{OK: false, Error: "не удалось прочитать запрос управления"})
		return
	}
	responseTimeout := 10 * time.Second
	switch req.Action {
	case "switch":
		responseTimeout = 50 * time.Second // клиент ждёт не более 45 с
	case "stop":
		responseTimeout = 25 * time.Second // клиент ждёт не более 20 с
	case "restart":
		responseTimeout = 20 * time.Second // клиент ждёт не более 15 с
	}
	_ = conn.SetDeadline(time.Now().Add(responseTimeout))
	replied := make(chan struct{})
	envelope := controlEnvelope{Request: req, Reply: func(resp Response) { _ = json.NewEncoder(conn).Encode(resp); close(replied) }}
	select {
	case s.requests <- envelope:
		select {
		case <-replied:
		case <-s.done:
		}
	case <-s.done:
		_ = json.NewEncoder(conn).Encode(Response{OK: false, Error: "управляющий канал остановлен"})
	}
}

func platformRequest(ctx context.Context, req Request) (Response, error) {
	return requestAt(ctx, paths.ControlPath(), req)
}

func requestAt(ctx context.Context, path string, req Request) (Response, error) {
	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return Response{}, fmt.Errorf("не удалось подключиться к управляющему каналу tunnelctl: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	req.Version = protocolVersion
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, err
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return Response{}, err
	}
	return resp, nil
}

func reverseAddress(id string) string { return filepath.Join(paths.RuntimeDir(), "r-"+id+".sock") }
