// Copyright 2021 Northern.tech AS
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

package connection

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"

	"github.com/mendersoftware/go-lib-micro/ws"
)

const (
	// Time allowed to write a message to the peer.
	writeWait = 4 * time.Second
	// Maximum message size allowed from peer.
	maxMessageSize = 8192
	// Time allowed to read the next pong message from the peer.
	defaultPingWait = time.Minute
)

func sleepyHandler(w http.ResponseWriter, r *http.Request) {
	var upgrade = websocket.Upgrader{}
	c, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()

	for {
		time.Sleep(4 * time.Second)
	}
}

func writeMessage(c *websocket.Conn, body []byte) {
	conn := &Connection{
		writeMutex:      sync.Mutex{},
		connection:      c,
		writeWait:       writeWait,
		maxMessageSize:  maxMessageSize,
		defaultPingWait: defaultPingWait,
	}

	m := &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypeShell,
			MsgType:   "any-type",
			SessionID: "any-session-id",
			Properties: map[string]interface{}{
				"status:": "ok",
			},
		},
		Body: body,
	}

	conn.WriteMessage(m)
}

const (
	helloMessage = "hello"
)

func helloHandler(w http.ResponseWriter, r *http.Request) {
	var upgrade = websocket.Upgrader{}
	c, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()

	for {
		writeMessage(c, []byte(helloMessage))
		time.Sleep(1 * time.Second)
	}
}

func TestNewConnection(t *testing.T) {
	t.Log("starting mock httpd with websockets")
	s := httptest.NewServer(http.HandlerFunc(sleepyHandler))
	assert.NotNil(t, s)
	defer s.Close()

	wsUrl := "ws" + strings.TrimPrefix(s.URL, "http")
	parsedUrl, err := url.Parse(wsUrl)
	assert.NoError(t, err)

	u := url.URL{Scheme: parsedUrl.Scheme, Host: parsedUrl.Host, Path: "/"}

	c, err := NewConnection(u, "some-token", writeWait, maxMessageSize, defaultPingWait)
	assert.NoError(t, err)
	assert.NotNil(t, c)
}

// stalledProxy accepts TCP connections but never answers, like the Mender
// client proxy while it is still connecting to the server.
func stalledProxy(t *testing.T) url.URL {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	var (
		mutex sync.Mutex
		conns []net.Conn
	)
	t.Cleanup(func() {
		l.Close()
		mutex.Lock()
		defer mutex.Unlock()
		for _, conn := range conns {
			conn.Close()
		}
	})
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			mutex.Lock()
			conns = append(conns, conn)
			mutex.Unlock()
		}
	}()
	return url.URL{Scheme: "ws", Host: l.Addr().String(), Path: "/"}
}

func TestNewConnectionContext_HandshakeTimeout(t *testing.T) {
	u := stalledProxy(t)

	start := time.Now()
	c, err := NewConnectionContext(context.Background(), u, "some-token",
		200*time.Millisecond, writeWait, maxMessageSize, defaultPingWait)
	assert.Nil(t, c)
	var netErr net.Error
	if assert.ErrorAs(t, err, &netErr) {
		assert.True(t, netErr.Timeout())
	}
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestNewConnectionContext_Cancel(t *testing.T) {
	u := stalledProxy(t)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)

	start := time.Now()
	c, err := NewConnectionContext(ctx, u, "some-token",
		0, writeWait, maxMessageSize, defaultPingWait)
	assert.Nil(t, c)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestNewConnectionContext_DialError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	u := url.URL{Scheme: "ws", Host: l.Addr().String(), Path: "/"}
	l.Close()

	c, err := NewConnectionContext(context.Background(), u, "some-token",
		time.Second, writeWait, maxMessageSize, defaultPingWait)
	assert.Nil(t, c)
	var opErr *net.OpError
	assert.ErrorAs(t, err, &opErr)
}

func TestNewConnectionContext_CancelWhenTCPConnected(t *testing.T) {
	u := stalledProxy(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectDone: func(string, string, error) { cancel() },
	})

	start := time.Now()
	c, err := NewConnectionContext(ctx, u, "some-token",
		10*time.Second, writeWait, maxMessageSize, defaultPingWait)
	assert.Nil(t, c)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestNewConnectionContext_CancelDuringHandshakeResponse(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(helloHandler))
	defer s.Close()
	u := url.URL{Scheme: "ws", Host: strings.TrimPrefix(s.URL, "http://"), Path: "/"}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotFirstResponseByte: cancel,
	})

	c, err := NewConnectionContext(ctx, u, "some-token",
		10*time.Second, writeWait, maxMessageSize, defaultPingWait)
	assert.Nil(t, c)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestNewConnectionContext_CancelAfterConnect(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(helloHandler))
	defer s.Close()
	u := url.URL{Scheme: "ws", Host: strings.TrimPrefix(s.URL, "http://"), Path: "/"}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := NewConnectionContext(ctx, u, "some-token",
		time.Second, writeWait, maxMessageSize, defaultPingWait)
	assert.NoError(t, err)
	if !assert.NotNil(t, c) {
		return
	}
	defer c.Close()
	cancel()

	m, err := c.ReadMessage()
	assert.NoError(t, err)
	if assert.NotNil(t, m) {
		assert.Equal(t, []byte(helloMessage), m.Body)
	}
}

func TestConnection_ReadMessage(t *testing.T) {
	expectedMessage := &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypeShell,
			MsgType:   "any-type",
			SessionID: "any-session-id",
			Properties: map[string]interface{}{
				"status:": "ok",
			},
		},
		Body: []byte(helloMessage),
	}

	t.Log("starting mock httpd with websockets")
	s := httptest.NewServer(http.HandlerFunc(helloHandler))
	assert.NotNil(t, s)
	defer s.Close()

	wsUrl := "ws" + strings.TrimPrefix(s.URL, "http")
	parsedUrl, err := url.Parse(wsUrl)
	assert.NoError(t, err)

	u := url.URL{Scheme: parsedUrl.Scheme, Host: parsedUrl.Host, Path: "/"}

	c, err := NewConnection(u, "some-token", writeWait, maxMessageSize, defaultPingWait)
	assert.NoError(t, err)
	time.Sleep(time.Second)
	m, err := c.ReadMessage()
	assert.NoError(t, err)
	assert.NotNil(t, m)
	t.Logf("read: '%s'", string(m.Body))
	assert.Equal(t, []byte(helloMessage), m.Body)
	assert.Equal(t, expectedMessage, m)
}

func TestConnection_WriteMessage(t *testing.T) {
	t.Log("starting mock httpd with websockets")
	s := httptest.NewServer(http.HandlerFunc(helloHandler))
	assert.NotNil(t, s)
	defer s.Close()

	wsUrl := "ws" + strings.TrimPrefix(s.URL, "http")
	parsedUrl, err := url.Parse(wsUrl)
	assert.NoError(t, err)

	u := url.URL{Scheme: parsedUrl.Scheme, Host: parsedUrl.Host, Path: "/"}

	c, err := NewConnection(u, "some-token", writeWait, maxMessageSize, defaultPingWait)
	assert.NoError(t, err)
	time.Sleep(time.Second)
	m, err := c.ReadMessage()
	assert.NoError(t, err)
	assert.NotNil(t, m)
	assert.Equal(t, []byte(helloMessage), m.Body)

	m.Body = []byte("hello")
	err = c.WriteMessage(m)
	assert.NoError(t, err)
}

func TestConnection_Close(t *testing.T) {
	t.Log("starting mock httpd with websockets")
	s := httptest.NewServer(http.HandlerFunc(sleepyHandler))
	assert.NotNil(t, s)
	defer s.Close()

	wsUrl := "ws" + strings.TrimPrefix(s.URL, "http")
	parsedUrl, err := url.Parse(wsUrl)
	assert.NoError(t, err)

	u := url.URL{Scheme: parsedUrl.Scheme, Host: parsedUrl.Host, Path: "/"}

	c, err := NewConnection(u, "some-token", writeWait, maxMessageSize, defaultPingWait)
	assert.NoError(t, err)
	assert.NotNil(t, c)

	assert.True(t, c.GetWriteTimeout() > 0)

	time.Sleep(time.Second)
	err = c.Close()
	assert.NoError(t, err)
}
