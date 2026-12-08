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

package session

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/mendersoftware/go-lib-micro/ws"
	wspf "github.com/mendersoftware/go-lib-micro/ws/portforward"
	"github.com/stretchr/testify/assert"
	"github.com/vmihailenco/msgpack/v5"
)

func getFreeTCPPort() int {
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		panic(err)
	}
	defer listener.Close()

	return listener.Addr().(*net.TCPAddr).Port
}

func TestPortForwarderConnectIPv6Literal(t *testing.T) {
	listener, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback not available: %s", err)
	}
	defer listener.Close()
	port := uint16(listener.Addr().(*net.TCPAddr).Port)

	for _, host := range []string{"::1", "[::1]"} {
		t.Run(host, func(t *testing.T) {
			f := &MenderPortForwarder{
				proto:          ws.ProtoTypePortForward,
				ResponseWriter: new(testWriter),
				mutexAck:       &sync.Mutex{},
			}
			err := f.Connect(wspf.PortForwardProtocolTCP, host, port)
			if assert.NoError(t, err) {
				f.Close(false)
			}
		})
	}
}

func TestPortForwarderConnectTimeout(t *testing.T) {
	old := portForwardDialTimeout
	portForwardDialTimeout = 200 * time.Millisecond
	defer func() { portForwardDialTimeout = old }()

	f := &MenderPortForwarder{
		proto:          ws.ProtoTypePortForward,
		ResponseWriter: new(testWriter),
		mutexAck:       &sync.Mutex{},
	}
	start := time.Now()
	// TEST-NET-1 (RFC 5737): never routed, so the connect either fails or
	// times out.
	err := f.Connect(wspf.PortForwardProtocolTCP, "192.0.2.1", 9)
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestPortForwardHandler(t *testing.T) {
	handler := PortForward()()

	// unkonwn message
	msg := &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:   ws.ProtoTypePortForward,
			MsgType: "dummy",
		},
	}
	w := new(testWriter)
	handler.ServeProtoMsg(msg, w)
	if !assert.Len(t, w.Messages, 1) {
		t.FailNow()
	}
	rsp := w.Messages[0]
	assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
	assert.Equal(t, wspf.MessageTypeError, rsp.Header.MsgType)

	msgError := &wspf.Error{}
	_ = msgpack.Unmarshal(rsp.Body, msgError)
	assert.Equal(t, errPortForwardUnkonwnMessageType.Error(), *msgError.Error)

	// new
	protocol := wspf.PortForwardProtocol(wspf.PortForwardProtocolTCP)
	remoteHost := "localhost"
	remotePort := uint16(getFreeTCPPort())
	portForwardNew := &wspf.PortForwardNew{
		Protocol:   &protocol,
		RemoteHost: &remoteHost,
		RemotePort: &remotePort,
	}
	body, _ := msgpack.Marshal(portForwardNew)
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardNew,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
		Body: body,
	}
	w = new(testWriter)
	handler.ServeProtoMsg(msg, w)
	if !assert.Len(t, w.Messages, 1) {
		t.FailNow()
	}
	rsp = w.Messages[0]
	assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
	assert.Equal(t, wspf.MessageTypeError, rsp.Header.MsgType)

	msgError = &wspf.Error{}
	_ = msgpack.Unmarshal(rsp.Body, msgError)
	assert.Contains(t, *msgError.Error, "connect: connection refused")

	// new - unknown protocol
	protocol = "dummy"
	remoteHost = "localhost"
	remotePort = uint16(getFreeTCPPort())
	portForwardNew = &wspf.PortForwardNew{
		Protocol:   &protocol,
		RemoteHost: &remoteHost,
		RemotePort: &remotePort,
	}
	body, _ = msgpack.Marshal(portForwardNew)
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardNew,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
		Body: body,
	}
	w = new(testWriter)
	handler.ServeProtoMsg(msg, w)
	if !assert.Len(t, w.Messages, 1) {
		t.FailNow()
	}
	rsp = w.Messages[0]
	assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
	assert.Equal(t, wspf.MessageTypeError, rsp.Header.MsgType)

	msgError = &wspf.Error{}
	_ = msgpack.Unmarshal(rsp.Body, msgError)
	assert.Contains(t, *msgError.Error, "unknown protocol: dummy")

	// stop
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardStop,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
	}
	w = new(testWriter)
	handler.ServeProtoMsg(msg, w)
	if !assert.Len(t, w.Messages, 1) {
		t.FailNow()
	}
	rsp = w.Messages[0]
	assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
	assert.Equal(t, wspf.MessageTypeError, rsp.Header.MsgType)

	msgError = &wspf.Error{}
	_ = msgpack.Unmarshal(rsp.Body, msgError)
	assert.Equal(t, errPortForwardUnkonwnConnection.Error(), *msgError.Error)

	// forward
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForward,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
	}
	w = new(testWriter)
	handler.ServeProtoMsg(msg, w)
	if !assert.Len(t, w.Messages, 1) {
		t.FailNow()
	}
	rsp = w.Messages[0]
	assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
	assert.Equal(t, wspf.MessageTypeError, rsp.Header.MsgType)

	msgError = &wspf.Error{}
	_ = msgpack.Unmarshal(rsp.Body, msgError)
	assert.Equal(t, errPortForwardUnkonwnConnection.Error(), *msgError.Error)
}

type CloseFunc func() error

func echoTCPServer(t *testing.T) (tcpPort int, close CloseFunc) {
	// mock echo TCP server
	tcpPort = getFreeTCPPort()
	var (
		conns    []net.Conn
		listener net.Listener
	)

	listener, err := net.Listen(wspf.PortForwardProtocolTCP, fmt.Sprintf("localhost:%d", tcpPort))
	if err != nil {
		t.Fatalf("failed to start echoTCPServer: %s", err.Error())
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					panic(err)
				}
				return
			}
			defer func() {
				if listener != nil {
					listener.Close()
				}
			}()
			go func(conn net.Conn) {
				conns = append(conns, conn)
				defer func() {
					if conn != nil {
						conn.Close()
					}
				}()
				_, err = io.Copy(conn, conn)
				if err != nil {
					if !errors.Is(err, net.ErrClosed) {
						t.Error(err)
					}
					return
				}
			}(conn)
		}
	}()
	closeOnce := new(sync.Once)
	return tcpPort, func() error {
		var errs Errors
		closeOnce.Do(func() {
			if listener != nil {
				err := listener.Close()
				if err != nil {
					errs = append(errs, err)
				}
			}
			for _, conn := range conns {
				err := conn.Close()
				if err != nil && !errors.Is(err, net.ErrClosed) {
					errs = append(errs, err)
				}
			}
		})
		if len(errs) > 0 {
			return errs
		}
		return nil
	}
}

func TestPortForwardHandlerSuccessfulConnection(t *testing.T) {
	handler := PortForward()()

	tcpPort, closeTCPServer := echoTCPServer(t)
	time.Sleep(2000 * time.Millisecond)

	// c1: new
	protocol := wspf.PortForwardProtocol(wspf.PortForwardProtocolTCP)
	remoteHost := "localhost"
	remotePort := uint16(tcpPort)
	portForwardNew := &wspf.PortForwardNew{
		Protocol:   &protocol,
		RemoteHost: &remoteHost,
		RemotePort: &remotePort,
	}
	body, _ := msgpack.Marshal(portForwardNew)
	msg := &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardNew,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
		Body: body,
	}
	w := new(testWriter)
	handler.ServeProtoMsg(msg, w)

	time.Sleep(200 * time.Millisecond)
	if !assert.Len(t, w.Messages, 1) {
		t.FailNow()
	}

	rsp := w.Messages[0]
	assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
	assert.Equal(t, wspf.MessageTypePortForwardNew, rsp.Header.MsgType)
	assert.Nil(t, rsp.Body)

	// c1: forward
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForward,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
		Body: []byte("abcdefghi"),
	}
	w.Messages = []*ws.ProtoMsg{}
	handler.ServeProtoMsg(msg, w)

	time.Sleep(200 * time.Millisecond)
	if !assert.Len(t, w.Messages, 2) {
		t.FailNow()
	}

	for _, rsp := range w.Messages {
		if rsp.Header.MsgType == wspf.MessageTypePortForwardAck {
			assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
			assert.Equal(t, wspf.MessageTypePortForwardAck, rsp.Header.MsgType)
			assert.Equal(t, "session", rsp.Header.SessionID)
			assert.Equal(t, "c1", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
		} else if rsp.Header.MsgType == wspf.MessageTypePortForward {
			assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
			assert.Equal(t, wspf.MessageTypePortForward, rsp.Header.MsgType)
			assert.Equal(t, "session", rsp.Header.SessionID)
			assert.Equal(t, "c1", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
			assert.Equal(t, []byte("abcdefghi"), rsp.Body)
		}
	}

	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardAck,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
	}
	handler.ServeProtoMsg(msg, w)

	// c2: new
	protocol = wspf.PortForwardProtocol(wspf.PortForwardProtocolTCP)
	remoteHost = "localhost"
	remotePort = uint16(tcpPort)
	portForwardNew = &wspf.PortForwardNew{
		Protocol:   &protocol,
		RemoteHost: &remoteHost,
		RemotePort: &remotePort,
	}
	body, _ = msgpack.Marshal(portForwardNew)
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardNew,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c2",
			},
		},
		Body: body,
	}
	w.Messages = []*ws.ProtoMsg{}
	handler.ServeProtoMsg(msg, w)

	time.Sleep(200 * time.Millisecond)
	if !assert.Len(t, w.Messages, 1) {
		t.FailNow()
	}

	rsp = w.Messages[0]
	assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
	assert.Equal(t, wspf.MessageTypePortForwardNew, rsp.Header.MsgType)
	assert.Equal(t, "session", rsp.Header.SessionID)
	assert.Equal(t, "c2", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
	assert.Nil(t, rsp.Body)

	// c1: forward, again
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForward,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
		Body: []byte("1234"),
	}
	w.Messages = []*ws.ProtoMsg{}
	handler.ServeProtoMsg(msg, w)

	time.Sleep(200 * time.Millisecond)
	if !assert.Len(t, w.Messages, 2) {
		t.FailNow()
	}

	for _, rsp := range w.Messages {
		if rsp.Header.MsgType == wspf.MessageTypePortForwardAck {
			assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
			assert.Equal(t, wspf.MessageTypePortForwardAck, rsp.Header.MsgType)
			assert.Equal(t, "session", rsp.Header.SessionID)
			assert.Equal(t, "c1", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
		} else if rsp.Header.MsgType == wspf.MessageTypePortForward {
			assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
			assert.Equal(t, wspf.MessageTypePortForward, rsp.Header.MsgType)
			assert.Equal(t, "session", rsp.Header.SessionID)
			assert.Equal(t, "c1", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
			assert.Equal(t, []byte("1234"), rsp.Body)
		}
	}

	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardAck,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
	}
	handler.ServeProtoMsg(msg, w)

	// c1: stop
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardStop,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
	}
	w.Messages = []*ws.ProtoMsg{}
	handler.ServeProtoMsg(msg, w)

	time.Sleep(200 * time.Millisecond)
	if !assert.Len(t, w.Messages, 1) {
		t.FailNow()
	}

	rsp = w.Messages[0]
	assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
	assert.Equal(t, wspf.MessageTypePortForwardStop, rsp.Header.MsgType)
	assert.Equal(t, "session", rsp.Header.SessionID)
	assert.Equal(t, "c1", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
	assert.Nil(t, rsp.Body)

	// c2: forward the message with the "stop" payload
	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForward,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c2",
			},
		},
		Body: []byte("stop"),
	}
	w.Messages = []*ws.ProtoMsg{}
	handler.ServeProtoMsg(msg, w)
	time.Sleep(100 * time.Millisecond)
	assert.NoError(t, closeTCPServer())

	time.Sleep(100 * time.Millisecond)
	if !assert.Len(t, w.Messages, 3) {
		t.FailNow()
	}

	for _, rsp := range w.Messages {
		if rsp.Header.MsgType == wspf.MessageTypePortForwardAck {
			assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
			assert.Equal(t, wspf.MessageTypePortForwardAck, rsp.Header.MsgType)
			assert.Equal(t, "session", rsp.Header.SessionID)
			assert.Equal(t, "c2", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
		} else if rsp.Header.MsgType == wspf.MessageTypePortForward {
			assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
			assert.Equal(t, wspf.MessageTypePortForward, rsp.Header.MsgType)
			assert.Equal(t, "session", rsp.Header.SessionID)
			assert.Equal(t, "c2", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
			assert.Equal(t, []byte("stop"), rsp.Body)
		} else if rsp.Header.MsgType == wspf.MessageTypePortForwardStop {
			assert.Equal(t, ws.ProtoTypePortForward, rsp.Header.Proto)
			assert.Equal(t, wspf.MessageTypePortForwardStop, rsp.Header.MsgType)
			assert.Equal(t, "session", rsp.Header.SessionID)
			assert.Equal(t, "c2", rsp.Header.Properties[wspf.PropertyConnectionID].(string))
			assert.Nil(t, rsp.Body)
		}
	}

	msg = &ws.ProtoMsg{
		Header: ws.ProtoHdr{
			Proto:     ws.ProtoTypePortForward,
			MsgType:   wspf.MessageTypePortForwardAck,
			SessionID: "session",
			Properties: map[string]interface{}{
				wspf.PropertyConnectionID: "c1",
			},
		},
	}
	handler.ServeProtoMsg(msg, w)
}

func portForwardNew(protocol wspf.PortForwardProtocol, host string, port uint16) *wspf.PortForwardNew {
	return &wspf.PortForwardNew{
		Protocol:   &protocol,
		RemoteHost: &host,
		RemotePort: &port,
	}
}

func TestPortForwardHandlerV2(t *testing.T) {
	t.Parallel()
	handler := PortForwardV2()()

	tcpPort, closeTCPServer := echoTCPServer(t)
	defer closeTCPServer()

	w := NewTestWriter(nil)
	_ = t.Run("new session", func(t *testing.T) {
		body, _ := msgpack.Marshal(portForwardNew(wspf.PortForwardProtocolTCP, "localhost", uint16(tcpPort)))
		handler.ServeProtoMsg(&ws.ProtoMsg{
			Header: ws.ProtoHdr{
				Proto:     ws.ProtoTypePortForwardV2,
				MsgType:   wspf.MessageTypePortForwardNew,
				SessionID: "session",
				Properties: map[string]interface{}{
					wspf.PropertyConnectionID: "c1",
				},
			},
			Body: body,
		}, w)
		select {
		case <-w.Called:
		case <-time.After(time.Second):
			t.Error("timeout waiting for response")
			t.FailNow()
		}
		_ = assert.Len(t, w.Messages, 1) &&
			assert.Equal(t, ws.ProtoTypePortForwardV2, w.Messages[0].Header.Proto) &&
			assert.Equal(t, wspf.MessageTypePortForwardNew, w.Messages[0].Header.MsgType)
		assert.Nil(t, w.Messages[0].Body)
	}) && t.Run("forward message to session", func(t *testing.T) {
		w.Messages = nil
		body := []byte("test data")
		handler.ServeProtoMsg(&ws.ProtoMsg{
			Header: ws.ProtoHdr{
				Proto:     ws.ProtoTypePortForwardV2,
				MsgType:   wspf.MessageTypePortForward,
				SessionID: "session",
				Properties: map[string]interface{}{
					wspf.PropertyConnectionID: "c1",
				},
			},
			Body: body,
		}, w)
		select {
		case <-w.Called:
		case <-time.After(time.Second * 2):
			t.Error("timeout waiting for response")
			t.FailNow()
		}
		_ = assert.Len(t, w.Messages, 1) &&
			assert.Equal(t, ws.ProtoTypePortForwardV2, w.Messages[0].Header.Proto) &&
			assert.Equal(t, wspf.MessageTypePortForward, w.Messages[0].Header.MsgType) &&
			assert.Equal(t, []byte("test data"), w.Messages[0].Body)
	}) && t.Run("error/invalid connection ID", func(t *testing.T) {
		w.Messages = nil
		body := []byte("test data")
		handler.ServeProtoMsg(&ws.ProtoMsg{
			Header: ws.ProtoHdr{
				Proto:     ws.ProtoTypePortForwardV2,
				MsgType:   wspf.MessageTypePortForward,
				SessionID: "session",
				Properties: map[string]interface{}{
					wspf.PropertyConnectionID: "f2",
				},
			},
			Body: body,
		}, w)
		select {
		case <-w.Called:
		case <-time.After(time.Second):
			t.Error("timeout waiting for response")
			t.FailNow()
		}
		_ = assert.Len(t, w.Messages, 1) &&
			assert.Equal(t, ws.ProtoTypePortForwardV2, w.Messages[0].Header.Proto) &&
			assert.Equal(t, wspf.MessageTypeError, w.Messages[0].Header.MsgType)
	}) && t.Run("close connection sends stop", func(t *testing.T) {
		w.Messages = nil
		select {
		case <-w.Called:
		// Make sure the channel is cleared first
		default:
		}
		assert.NoError(t, closeTCPServer(), "error closing connections")
		select {
		case <-w.Called:
		case <-time.After(time.Second):
			t.Error("timeout waiting for response")
			t.FailNow()
		}
		_ = assert.Len(t, w.Messages, 1) &&
			assert.Equal(t, ws.ProtoTypePortForwardV2, w.Messages[0].Header.Proto) &&
			assert.Equal(t, wspf.MessageTypePortForwardStop, w.Messages[0].Header.MsgType)
	})
}
