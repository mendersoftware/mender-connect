// Copyright 2023 Northern.tech AS
//
//    Licensed under the Apache License, Version 2.0 (the "License");
//    you may not use this file except in compliance with the License.
//    You may obtain a copy of the License at
//
//        http://www.apache.org/licenses/LICENSE-2.0
//
//    Unless required by applicable law or agreed to in writing, software
//    distributed under the License is distributed on an "AS IS" BASIS,
//    WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//    See the License for the specific language governing permissions and
//    limitations under the License.

package connectionmanager

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mendersoftware/go-lib-micro/ws"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/vmihailenco/msgpack/v5"
)

const waitForWebsocketServer = 2 * time.Second

func init() {
	DefaultPingWait = 10 * time.Second
}

func newWebsocketServer() *http.Server {
	var upgrader = websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return true
		},
	}
	m := http.NewServeMux()
	s := http.Server{Addr: "localhost:8999", Handler: m}
	m.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			panic(err)
		}
		defer conn.Close()

		msg := ws.ProtoMsg{
			Header: ws.ProtoHdr{
				Proto: ws.ProtoTypeShell,
			},
			Body: []byte("dummy"),
		}
		data, _ := msgpack.Marshal(msg)
		_ = conn.WriteMessage(websocket.BinaryMessage, data)

		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				panic(err)
			}
			log.Println(data)
		}
	})
	return &s
}

func TestGetWriteTimeout(t *testing.T) {
	timeOut := GetWriteTimeout()
	assert.Equal(t, writeWait, timeOut)
}

func TestGetWsScheme(t *testing.T) {
	assert.Equal(t, "wss", getWebSocketScheme("https"))
	assert.Equal(t, "ws", getWebSocketScheme("http"))
	assert.Equal(t, "wss", getWebSocketScheme("wss"))
	assert.Equal(t, "ws", getWebSocketScheme("ws"))
}

func TestConnect(t *testing.T) {
	srv := newWebsocketServer()
	go func() {
		_ = srv.ListenAndServe()
	}()
	defer func() {
		_ = srv.Shutdown(context.Background())
	}()

	_ = Close(ws.ProtoTypeShell)

	time.Sleep(waitForWebsocketServer)

	ctx := context.Background()
	err := Connect(ws.ProtoTypeShell, "ws://localhost:8999", "/ws", "token", ctx)
	assert.Nil(t, err)

	msg, err := Read(ws.ProtoTypeShell)
	assert.Nil(t, err)
	assert.Equal(t, []byte("dummy"), msg.Body)

	err = Write(ws.ProtoTypeShell, &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto: ws.ProtoTypeShell,
		},
		Body: []byte("dummy"),
	})
	assert.Nil(t, err)

	err = Close(ws.ProtoTypeShell)
	assert.Nil(t, err)
}

func TestReconnect(t *testing.T) {
	srv := newWebsocketServer()
	go func() {
		_ = srv.ListenAndServe()
	}()
	defer func() {
		_ = srv.Shutdown(context.Background())
	}()

	time.Sleep(waitForWebsocketServer)

	_ = Close(ws.ProtoTypeShell)

	ctx := context.Background()
	err := Reconnect(ws.ProtoTypeShell, "ws://localhost:8999", "/ws", "token", ctx)
	assert.Nil(t, err)

	err = Close(ws.ProtoTypeShell)
	assert.Nil(t, err)
}

func TestConnectFailed(t *testing.T) {
	old := a
	a = &expBackoff{
		attempts:     0,
		maxBackoff:   120 * time.Second,
		smallestUnit: time.Second,
	}
	_ = Close(ws.ProtoTypeShell)

	ctx := context.Background()
	err := Connect(ws.ProtoTypeShell, "wrong-url", "/ws", "token", ctx)
	assert.NotNil(t, err)
	a = old
}

func TestConnectWithoutContext(t *testing.T) {
	old := a
	a = &expBackoff{
		attempts:     0,
		maxBackoff:   120 * time.Second,
		smallestUnit: time.Second,
	}
	defer func() { a = old }()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	addr := l.Addr().String()
	l.Close()

	err = connect(ws.ProtoTypeShell, "http://"+addr, "/ws", "token", nil)
	var opErr *net.OpError
	assert.ErrorAs(t, err, &opErr)
}

func TestCancelReconnectionDuringHandshake(t *testing.T) {
	old := a
	a = &expBackoff{
		attempts:     0,
		maxBackoff:   120 * time.Second,
		smallestUnit: time.Second,
	}
	defer func() { a = old }()

	// Accepts connections but never answers, like the Mender client proxy
	// while it is still connecting to the server.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	conns := make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conns <- conn
		}
	}()
	defer func() {
		l.Close()
		for {
			select {
			case conn := <-conns:
				conn.Close()
			default:
				return
			}
		}
	}()

	connectErr := make(chan error, 1)
	go func() {
		connectErr <- Reconnect(ws.ProtoTypeShell,
			"http://"+l.Addr().String(), "/ws", "token", context.Background())
	}()

	assert.Eventually(t, func() bool {
		return IsReconnecting(ws.ProtoTypeShell)
	}, 5*time.Second, 10*time.Millisecond)
	assert.True(t, CancelReconnection(ws.ProtoTypeShell))

	select {
	case err := <-connectErr:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Reconnect did not return after CancelReconnection")
	}
}

func TestIsTimeout(t *testing.T) {
	assert.True(t, isTimeout(context.DeadlineExceeded))
	assert.True(t, isTimeout(&net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}))
	assert.False(t, isTimeout(context.Canceled))
	assert.False(t, isTimeout(errors.New("connection refused")))
}

func TestIsLoopback(t *testing.T) {
	assert.True(t, isLoopback("localhost"))
	assert.True(t, isLoopback("127.0.0.1"))
	assert.True(t, isLoopback("::1"))
	assert.False(t, isLoopback("eu.hosted.mender.io"))
	assert.False(t, isLoopback("2603:1020:203:6::130"))
}

func TestConnectTimeoutWarnsAboutStalledProxy(t *testing.T) {
	oldBackoff := a
	a = &expBackoff{
		attempts:     0,
		maxBackoff:   120 * time.Second,
		smallestUnit: time.Second,
	}
	oldTimeout := ConnectTimeout
	ConnectTimeout = 200 * time.Millisecond
	defer func() {
		a = oldBackoff
		ConnectTimeout = oldTimeout
	}()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	conns := make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conns <- conn
		}
	}()
	defer func() {
		l.Close()
		for {
			select {
			case conn := <-conns:
				conn.Close()
			default:
				return
			}
		}
	}()

	var logs bytes.Buffer
	logrus.SetOutput(&logs)
	err = connect(ws.ProtoTypeShell, "http://"+l.Addr().String(), "/ws", "token",
		context.Background())
	logrus.SetOutput(os.Stderr)

	assert.True(t, isTimeout(err))
	assert.Contains(t, logs.String(), "did not complete the websocket handshake within 200ms")
}

func TestCloseFailed(t *testing.T) {
	err := Close(12345)
	assert.Error(t, err)

}
func TestWriteFailed(t *testing.T) {
	err := Write(12345, nil)
	assert.Error(t, err)
}
func TestExponentialBackoffTimeCalculation(t *testing.T) {
	var b expBackoff = expBackoff{
		attempts:     0,
		maxBackoff:   1800 * time.Second,
		smallestUnit: time.Second,
	}
	// Test with 1 second interval
	for i := 0; i < 3; i++ {
		b.attempts = i
		intvl := b.GetExponentialBackoffTime()
		assert.Equal(t, intvl, 1*b.smallestUnit+b.randomInterval)
	}
	// Test with 2 second interval
	for i := 3; i < 6; i++ {
		b.attempts = i
		intvl := b.GetExponentialBackoffTime()
		assert.Equal(t, intvl, 2*b.smallestUnit+b.randomInterval)
	}
	// Test with 32 second interval
	for i := 15; i < 18; i++ {
		b.attempts = i
		intvl := b.GetExponentialBackoffTime()
		assert.Equal(t, intvl, 32*b.smallestUnit+b.randomInterval)
	}
}

func TestResetBackoff(t *testing.T) {
	var b expBackoff = expBackoff{
		attempts:     21,
		smallestUnit: time.Second,
	}
	assert.Equal(t, b.attempts, 21)
	b.resetBackoff()
	assert.Equal(t, b.attempts, 0)
}

func TestMaxBackoff(t *testing.T) {
	var b expBackoff = expBackoff{
		attempts:     50,
		maxBackoff:   1800 * time.Second,
		smallestUnit: time.Second,
	}
	for i := 0; i < 10; i++ {
		intvl := b.GetExponentialBackoffTime()
		assert.Equal(t, intvl, 1800*b.smallestUnit+b.randomInterval)
		b.attempts++
	}
}
