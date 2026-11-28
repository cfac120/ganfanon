//go:build integration

// 集成断言辅助：HTTP 请求、位点 / 未读读取、事件投递（经真实 Processor 闭环）。

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/cfac120/ganfanon/services/notify-svc/internal/consumer"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/model"
	"github.com/cfac120/ganfanon/services/notify-svc/internal/service"
)

func newJSONRequest(method, url, body, token string) (*http.Request, error) {
	var req *http.Request
	var err error
	if body == "" {
		req, err = http.NewRequest(method, url, nil)
	} else {
		req, err = http.NewRequest(method, url, strings.NewReader(body))
		if req != nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, nil
}

// doRequestE 是 doRequest 的无断言版本。
func doRequestE(srv *httptest.Server, req *http.Request) (int, error) {
	// 用 srv.Client() 走真实 TCP，覆盖 httptest.Server 的完整链路。
	req.URL.Scheme = "http"
	req.URL.Host = strings.TrimPrefix(srv.URL, "http://")
	resp, err := srv.Client().Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, nil
}

// doRequest 经真实 router 执行请求并返回状态码。
func doRequest(t *testing.T, srv *httptest.Server, req *http.Request) int {
	t.Helper()
	code, err := doRequestE(srv, req)
	require.NoError(t, err)
	return code
}

// getJSON 取响应体 JSON。
func getJSON(t *testing.T, a *testApp, path, userID, role string) (int, map[string]any) {
	t.Helper()
	req, err := newJSONRequest("GET", a.server.URL+path, "", a.token(userID, role))
	require.NoError(t, err)
	resp, err := a.server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var m map[string]any
	if resp.StatusCode != http.StatusNoContent {
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&m))
	}
	return resp.StatusCode, m
}

func readSeqOf(t *testing.T, a *testApp, convID, userID string) uint64 {
	t.Helper()
	conv, err := a.store.GetConversation(context.Background(), convID)
	require.NoError(t, err)
	for _, p := range conv.Participants {
		if p.UserID == userID {
			return p.LastReadSeq
		}
	}
	t.Fatalf("user %s not a participant", userID)
	return 0
}

func unreadOf(t *testing.T, a *testApp, userID, convID string) int64 {
	t.Helper()
	counts, err := a.store.UnreadCounts(context.Background(), userID, []string{convID})
	require.NoError(t, err)
	return counts[convID]
}

func inboxUnread(t *testing.T, a *testApp, userID string) int64 {
	t.Helper()
	code, m := getJSON(t, a, "/api/v1/notifications/unread-count", userID, "sales")
	require.Equal(t, 200, code)
	n, _ := m["unread_count"].(float64)
	return int64(n)
}

// deliverEvent 经**真实 Processor 闭环**投递一条事件（不绕开幂等 / 重试 / 死信）。
// group 由事件名推导；commit 记录调用次数供时序断言。
func (a *testApp) deliverEvent(eventType, eventID string, payload map[string]any) error {
	a.t.Helper()
	_, err := a.deliverEventWithCommit(eventType, eventID, payload)
	return err
}

func (a *testApp) deliverEventWithCommit(eventType, eventID string, payload map[string]any) (int, error) {
	a.t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(a.t, err)
	group, topic := groupFor(eventType)
	m := consumer.Message{
		Topic: topic, Value: raw,
		Headers: []sarama.RecordHeader{{Key: []byte("event_type"), Value: []byte(eventType)}},
	}
	commits := 0
	perr := a.proc.Process(context.Background(), m, group, func() error { commits++; return nil })
	return commits, perr
}

// groupFor 由事件名定位消费组与 topic（与 GroupSpecs 同源）。
func groupFor(eventType string) (group, topic string) {
	topics := consumer.Topics{Order: "it-order", Sourcing: "it-sourcing", User: "it-user", Coupon: "it-coupon"}
	for _, s := range consumer.GroupSpecs(topics) {
		if s.Events[eventType] {
			return s.Group, s.Topic
		}
	}
	return consumer.GroupOrder, topics.Order
}

// deadLetterCount 统计死信行数。
func (a *testApp) deadLetterCount() int64 {
	return a.countDocs(model.CollConsumerDeadLetter, bson.M{})
}

// waitDeadLetter 等死信落盘（真实 I/O 有界轮询）。
func (a *testApp) waitDeadLetter(n int64) {
	a.t.Helper()
	waitUntil(a.t, 10*time.Second, func() bool { return a.deadLetterCount() >= n }, "dead letter persisted")
}

// notificationRows 取某事件的全部 inbox 行。
func (a *testApp) notificationRows(eventID string) []model.Notification {
	a.t.Helper()
	rows, err := a.store.FindNotificationsByEvent(context.Background(), eventID)
	require.NoError(a.t, err)
	return rows
}

// readUntilE 是 readUntil 的无断言版本。
func readUntilE(c *websocket.Conn, want string, timeout time.Duration) (service.OutboundFrame, []service.OutboundFrame, error) {
	var others []service.OutboundFrame
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		f, err := readFrameE(c, time.Until(deadline))
		if err != nil {
			return service.OutboundFrame{}, others, err
		}
		if f.FrameType == want {
			return f, others, nil
		}
		others = append(others, f)
	}
	return service.OutboundFrame{}, others, fmt.Errorf("timed out waiting for frame %s (saw %d others)", want, len(others))
}

// readUntil 读帧直到出现目标 frame_type，其余帧一并返回。
// N44：客户端一律按 frame_type 分派，**不依赖帧到达顺序**——发送方自己的
// chat_message 回显可能先于 send_ack 到达（先落库再广播，N31）。
func readUntil(t *testing.T, c *websocket.Conn, want string, timeout time.Duration) (service.OutboundFrame, []service.OutboundFrame) {
	t.Helper()
	f, others, err := readUntilE(c, want, timeout)
	require.NoError(t, err)
	return f, others
}

// ackOfE 是 ackOf 的无断言版本。
func ackOfE(f service.OutboundFrame) (service.SendAck, error) {
	raw, err := json.Marshal(f.Payload)
	if err != nil {
		return service.SendAck{}, err
	}
	var ack service.SendAck
	if err := json.Unmarshal(raw, &ack); err != nil {
		return service.SendAck{}, err
	}
	return ack, nil
}

// ackOf 从 send_ack 帧解出 SendAck。
func ackOf(t *testing.T, f service.OutboundFrame) service.SendAck {
	t.Helper()
	ack, err := ackOfE(f)
	require.NoError(t, err)
	return ack
}
