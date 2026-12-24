package main

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	frpio "github.com/fatedier/golib/io"
	"github.com/hashicorp/yamux"
)

// La work conn aparcada en el pool del relay espera StartWorkConn
// sin deadline (como ThowiLabs-MCP): si el cliente la cerraba a
// los 10 s, el pool quedaba con conexiones muertas y la URL
// publica daba el 404 de Gradio con el control vivo (zombi).
func TestWorkConnAparcadaSinDeadline(t *testing.T) {
	// Servicio local eco.
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go io.Copy(c, c)
		}
	}()
	// Par yamux cliente/servidor sobre TCP local.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type resultado struct {
		datos string
		err   error
	}
	resCh := make(chan resultado, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			resCh <- resultado{"", err}
			return
		}
		mux, err := yamux.Server(conn, nil)
		if err != nil {
			resCh <- resultado{"", err}
			return
		}
		stream, err := mux.AcceptStream()
		if err != nil {
			resCh <- resultado{"", err}
			return
		}
		var nw frpNewWorkConn
		if err := frpCtl.ReadMsgInto(stream, &nw); err != nil {
			resCh <- resultado{"", err}
			return
		}
		// Aparcada: el relay tarda en asignarla a una peticion.
		time.Sleep(400 * time.Millisecond)
		if err := frpCtl.WriteMsg(stream, &frpStartWorkConn{ProxyName: "x"}); err != nil {
			resCh <- resultado{"", err}
			return
		}
		remote, err := frpio.WithEncryption(stream, []byte(gradioToken))
		if err != nil {
			resCh <- resultado{"", err}
			return
		}
		remote = frpio.WithCompression(remote)
		if _, err := remote.Write([]byte("hola")); err != nil {
			resCh <- resultado{"", err}
			return
		}
		buf := make([]byte, 4)
		_ = stream.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, err = io.ReadFull(remote, buf)
		resCh <- resultado{string(buf), err}
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	mux, err := yamux.Client(conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()
	go gradioWorkConn(context.Background(), mux, "run1", echo.Addr().String())
	select {
	case r := <-resCh:
		if r.err != nil || r.datos != "hola" {
			t.Fatalf("work conn aparcada: %q %v", r.datos, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("la work conn aparcada no completo")
	}
}
