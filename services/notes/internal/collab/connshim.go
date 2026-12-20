package collab

import (
	"time"

	"github.com/gorilla/websocket"
)

// connShim narrows *websocket.Conn to the methods the room/conn pumps use.
type connShim struct {
	conn *websocket.Conn
}

func (c *connShim) Close() error { return c.conn.Close() }

func (c *connShim) ReadMessage() (int, []byte, error) { return c.conn.ReadMessage() }

func (c *connShim) WriteMessage(messageType int, data []byte) error {
	return c.conn.WriteMessage(messageType, data)
}

func (c *connShim) SetReadDeadline(t time.Time) error { return c.conn.SetReadDeadline(t) }

func (c *connShim) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

func (c *connShim) SetPongHandler(h func(string) error) { c.conn.SetPongHandler(h) }

func (c *connShim) WriteControl(messageType int, data []byte, deadline time.Time) error {
	return c.conn.WriteControl(messageType, data, deadline)
}
