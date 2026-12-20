package collab

import (
	"fmt"

	"google.golang.org/protobuf/proto"

	pb "github.com/Ajay01103/go-notion/notes/gen/pb"
)

// Small internal representation that hides protobuf oneof plumbing.

type clientFrameKind int

const (
	clientFrameNone clientFrameKind = iota
	clientFrameHello
	clientFramePush
	clientFrameAwareness
	clientFramePing
)

type clientFrame struct {
	kind          clientFrameKind
	hello         *pb.Hello
	push          *pb.Push
	awareness     []byte
	payloadSize   int
}

func decodeClientFrame(data []byte, out *clientFrame) error {
	var cf pb.ClientFrame
	if err := proto.Unmarshal(data, &cf); err != nil {
		return err
	}
	body := cf.GetBody()
	switch b := body.(type) {
	case *pb.ClientFrame_Hello:
		out.kind = clientFrameHello
		out.hello = b.Hello
	case *pb.ClientFrame_Push:
		out.kind = clientFramePush
		out.push = b.Push
		size := 0
		for _, u := range b.Push.GetUpdates() {
			size += len(u)
		}
		out.payloadSize = size
	case *pb.ClientFrame_Awareness:
		out.kind = clientFrameAwareness
		out.awareness = b.Awareness.GetPayload()
	case *pb.ClientFrame_Ping:
		out.kind = clientFramePing
	default:
		out.kind = clientFrameNone
	}
	return nil
}

type serverFrameKind int

const (
	serverFrameNone serverFrameKind = iota
	serverFrameWelcome
	serverFrameUpdates
	serverFrameCaughtUp
	serverFrameAck
	serverFrameAwareness
	serverFramePeerLeft
	serverFrameError
	serverFramePong
)

type serverFrame struct {
	kind       serverFrameKind
	welcome    *pb.Welcome
	updates    *pb.Updates
	caughtUp   *pb.CaughtUp
	ack        *pb.Ack
	awareness  *pb.AwarenessRelay
	peerLeft   *pb.PeerLeft
	err        *pb.Error
}

func encodeServerFrame(f *serverFrame) []byte {
	sf := &pb.ServerFrame{}
	switch f.kind {
	case serverFrameWelcome:
		sf.Body = &pb.ServerFrame_Welcome{Welcome: f.welcome}
	case serverFrameUpdates:
		sf.Body = &pb.ServerFrame_Updates{Updates: f.updates}
	case serverFrameCaughtUp:
		sf.Body = &pb.ServerFrame_CaughtUp{CaughtUp: f.caughtUp}
	case serverFrameAck:
		sf.Body = &pb.ServerFrame_Ack{Ack: f.ack}
	case serverFrameAwareness:
		sf.Body = &pb.ServerFrame_Awareness{Awareness: f.awareness}
	case serverFramePeerLeft:
		sf.Body = &pb.ServerFrame_PeerLeft{PeerLeft: f.peerLeft}
	case serverFrameError:
		sf.Body = &pb.ServerFrame_Error{Error: f.err}
	case serverFramePong:
		// No pong frame in protocol; use empty CaughtUp? Use Error? Keep a
		// zero-value Updates frame as keepalive response.
		sf.Body = &pb.ServerFrame_Updates{Updates: &pb.Updates{}}
	}
	out, _ := proto.Marshal(sf)
	return out
}

func errorFrame(code, msg string, fatal bool) []byte {
	return encodeServerFrame(&serverFrame{
		kind: serverFrameError,
		err:  &pb.Error{Code: code, Message: msg, Fatal: fatal},
	})
}

func updatesFrame(items []*pb.Logged) []byte {
	return encodeServerFrame(&serverFrame{kind: serverFrameUpdates, updates: &pb.Updates{Items: items}})
}

func loggedItem(seq int64, data []byte, userID string) *pb.Logged {
	return &pb.Logged{Seq: seq, Data: data, UserId: userID}
}

var _ = fmt.Sprintf
