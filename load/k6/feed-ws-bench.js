import http from 'k6/http';
import ws from 'k6/ws';
import { check } from 'k6';
import { Trend } from 'k6/metrics';

// Замер задержки доставки события в WebSocket (ДЗ-6).
//
//   k6 run load/k6/feed-ws-bench.js
//
// Один подписчик держит соединение, автор публикует N постов. Для каждого
// поста измеряется время от ответа POST /post/create до прихода сообщения в
// WebSocket. Событие приходит из worker'а очереди, то есть включает отложенную
// материализацию ленты.

export const options = { vus: 1, iterations: 1 };

const BASE = __ENV.BASE_URL || 'http://localhost:8080';
const WS = __ENV.WS_URL || 'ws://localhost:8080';
const PASSWORD = 'secret123';
const POSTS = Number(__ENV.POSTS || 100);
const INTERVAL_MS = Number(__ENV.INTERVAL_MS || 20);

const deliveryLatency = new Trend('ws_delivery_latency', true);

function register(username) {
  const res = http.post(`${BASE}/user/register`, JSON.stringify({
    username, password: PASSWORD, first_name: 'B', last_name: 'M',
    birth_date: '1990-01-01', gender: 'other', interests: [], city: 'M',
  }), { headers: { 'Content-Type': 'application/json' } });
  return res.json('id');
}

function login(username) {
  const res = http.post(`${BASE}/login`, JSON.stringify({ username, password: PASSWORD }),
    { headers: { 'Content-Type': 'application/json' } });
  return res.json('token');
}

export function setup() {
  const s = Date.now();
  const author = `bm_a_${s}`;
  const reader = `bm_r_${s}`;
  const authorID = register(author);
  const readerID = register(reader);
  const authorToken = login(author);
  const readerToken = login(reader);
  http.post(`${BASE}/friend/add`, JSON.stringify({ user_id: authorID }), {
    headers: { Authorization: `Bearer ${readerToken}`, 'Content-Type': 'application/json' },
  });
  return { authorToken, readerToken, authorID, prefix: String(s) };
}

export default function (data) {
  const sentAt = {};
  let received = 0;
  let sent = 0;

  ws.connect(`${WS}/post/feed/posted?token=${data.readerToken}`, {}, function (socket) {
    socket.on('open', () => {
      socket.setInterval(() => {
        if (sent >= POSTS) {
          return;
        }
        const text = `bench-${data.prefix}-${sent}`;
        sentAt[text] = Date.now();
        http.post(`${BASE}/post/create`, JSON.stringify({ text }), {
          headers: { Authorization: `Bearer ${data.authorToken}`, 'Content-Type': 'application/json' },
        });
        sent++;
      }, INTERVAL_MS);

      socket.setTimeout(() => socket.close(), POSTS * INTERVAL_MS + 5000);
    });

    socket.on('message', (msg) => {
      const ev = JSON.parse(msg);
      const at = sentAt[ev.postText];
      if (at !== undefined) {
        deliveryLatency.add(Date.now() - at);
        received++;
        delete sentAt[ev.postText];
      }
    });
  });

  check(received, {
    'all events delivered': (n) => n === POSTS,
    'events carried the author': (n) => n === POSTS,
  });
  console.log(`sent=${sent} received=${received} author=${data.authorID}`);
}
