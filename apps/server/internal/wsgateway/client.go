package wsgateway

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	"morse/server/internal/rpc"
)

const (
	writeTimeout = 30 * time.Second
	readIdle     = 60 * time.Second
	pingInterval = 30 * time.Second
	maxPayload   = 1 << 20
)

// Client is a single mime socket bound to an authenticated session on this node.
type Client struct {
	gw   *Gateway
	conn *websocket.Conn

	userID    string
	sessionID string
	ip        string

	// chatIDs is the snapshot of message threads this client may read/write.
	chatIDs map[string]struct{}
	// presenceSubs are the user ids this client wants presence udpates for.
	presenceSubs map[string]struct{}

	out chan []byte

	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
	closed atomic.Bool
}

// sendEnvelope serialises env and queues it on the outbox. A slow consumer is
// dropped rather than blocking the node; the client resyncs on the next gap.
func (c *Client) sendEnvelope(env *rpc.ServerEnvelope) {
	b, err := proto.Marshal(env)
	if err != nil {
		return
	}
	c.gw.metrics.WSMessagesOut.Inc()
	select {
	case c.out <- b:
	default:
		c.gw.logger.Warn("ws: dropping envelope for slow consumer",
			"user", c.userID, "session", c.sessionID)
		c.gw.metrics.MessagesDropped.Inc()
	}
}

func (c *Client) sendError(requestID string, code rpc.ErrorCode, message string) {
	c.sendEnvelope(&rpc.ServerEnvelope{
		RequestId: requestID,
		Msg: &rpc.ServerEnvelope_Error{Error: &rpc.ServerError{
			Code:    code,
			Message: message,
		}},
	})
}

func (c *Client) sendAck(requestID string, ack *rpc.Ack) {
	c.sendEnvelope(&rpc.ServerEnvelope{
		RequestId: requestID,
		Msg:       &rpc.ServerEnvelope_Ack{Ack: ack},
	})
}

func (c *Client) sendPong(requestID string) {
	c.sendEnvelope(&rpc.ServerEnvelope{
		RequestId: requestID,
		Msg:       &rpc.ServerEnvelope_Pong{Pong: &rpc.Pong{ServerTime: uint64(time.Now().UnixMilli())}},
	})
}

func (c *Client) sendHello(user *rpc.User) {
	c.sendEnvelope(&rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_Hello{Hello: &rpc.Hello{
			Self:       user,
			ServerTime: uint64(time.Now().UnixMilli()),
		}},
	})
}

// pong replies to a heartbeat so the client can bound latency without
// paying for a full round trip.
func (c *Client) pong(reqID string) {
	c.sendPong(reqID)
}

// writeLoop drains the outbox; a failed write terminates the session.
func (c *Client) writeLoop() {
	defer c.close()
	for {
		select {
		case <-c.ctx.Done():
			return
		case b := <-c.out:
			wctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
			err := c.conn.Write(wctx, websocket.MessageBinary, b)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

// readLoop consumes client envelopes synchronously so the per-connection
// ordering the sync protocol depends on is preserved.
func (c *Client) readLoop() {
	defer c.close()
	for {
		rctx, cancel := context.WithTimeout(c.ctx, readIdle)
		_, data, err := c.conn.Read(rctx)
		cancel()
		if err != nil {
			return
		}
		c.gw.metrics.WSMessagesIn.Inc()

		var env rpc.ClientEnvelope
		if err := proto.Unmarshal(data, &env); err != nil {
			c.sendError("", rpc.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "malformed envelope")
			continue
		}
		c.gw.dispatch(c, &env)
	}
}

// close tears down the session exactly once.
func (c *Client) close() {
	c.closed.Store(true)
	c.once.Do(func() {
		c.cancel()
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
		c.gw.unregister(c)
	})
}
