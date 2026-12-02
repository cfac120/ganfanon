// ws.js — 询盘 WebSocket 客户端（FW3 / N1 / N24）。
//
// 手写 ES 模块，零构建、无 npm。/ws/chat 直连 notify-svc（不经 gateway），
// 本地为 ws://localhost:8089，K8s 由 Ingress 以同源 wss://<host> 承载。
// token 走查询参数（浏览器 WebSocket 不能自定义请求头，N2）。
//
// 自愈口径（N24 ②）：断线后按退避重连，并以 catchup_messages 的 last_seq 跳号补齐；
// 本模块不持久化任何凭据，access token 由调用方从内存传入。

const DEFAULT_LOCAL_URL = "ws://localhost:8089/ws/chat";
const MAX_BACKOFF_MS = 30000;
const BASE_BACKOFF_MS = 500;

/** 按当前拓扑推导 WebSocket 基址：本地裸跑用 8089，其余用同源 wss/ws。 */
export function resolveWsBase(loc = window.location) {
  if (loc.hostname === "localhost" && loc.port === "8080") {
    return DEFAULT_LOCAL_URL;
  }
  const scheme = loc.protocol === "https:" ? "wss:" : "ws:";
  return `${scheme}//${loc.host}/ws/chat`;
}

/**
 * 打开一条会话连接。
 * @param {string} accessToken 内存中的 access token（不带 Bearer 前缀）
 * @param {(frame: object) => void} onFrame 服务端帧回调
 * @param {(state: string) => void} [onState] 连接状态回调
 * @returns {{close: () => void, send: (obj: object) => void, lastSeq: () => number}}
 */
export function openChat(accessToken, onFrame, onState) {
  let socket = null;
  let closedByUser = false;
  let attempt = 0;
  let lastSeq = 0;
  let timer = 0;

  const notify = (s) => { if (onState) onState(s); };

  const connect = () => {
    if (closedByUser) return;
    const url = `${resolveWsBase()}?token=${encodeURIComponent(accessToken)}`;
    socket = new WebSocket(url);
    notify("connecting");

    socket.addEventListener("open", () => {
      attempt = 0;
      notify("open");
      if (lastSeq > 0) {
        socket.send(JSON.stringify({ type: "catchup_messages", last_seq: lastSeq }));
      }
    });

    socket.addEventListener("message", (ev) => {
      let frame;
      try {
        frame = JSON.parse(ev.data);
      } catch {
        return; // 非 JSON 帧一律丢弃，不做 eval
      }
      if (typeof frame.seq === "number" && frame.seq > lastSeq) {
        lastSeq = frame.seq;
      }
      onFrame(frame);
    });

    socket.addEventListener("close", () => {
      notify("closed");
      if (closedByUser) return;
      const delay = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * 2 ** attempt);
      attempt += 1;
      timer = window.setTimeout(connect, delay);
    });

    socket.addEventListener("error", () => notify("error"));
  };

  connect();

  return {
    close() {
      closedByUser = true;
      window.clearTimeout(timer);
      if (socket) socket.close();
    },
    send(obj) {
      if (socket && socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify(obj));
      }
    },
    lastSeq() {
      return lastSeq;
    },
  };
}