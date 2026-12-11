import http from 'k6/http';
import ws from 'k6/ws';
import { check } from 'k6';

// Проверка онлайн-обновления ленты (ДЗ-6).
//
//   k6 run load/k6/feed-ws-check.js
//
// Сценарий: B и A — друзья. B открывает WebSocket на /post/feed/posted,
// A создаёт пост — B должен получить событие {postId, postText,
// author_user_id}. Затем то же самое для C, который другу не является: он не
// должен получить ничего.

export const options = { vus: 1, iterations: 1 };

const BASE = __ENV.BASE_URL || 'http://localhost:8080';
const WS = __ENV.WS_URL || 'ws://localhost:8080';
const PASSWORD = 'secret123';

function register(username) {
  const res = http.post(`${BASE}/user/register`, JSON.stringify({
    username, password: PASSWORD, first_name: 'W', last_name: 'S',
    birth_date: '1990-01-01', gender: 'other', interests: [], city: 'M',
  }), { headers: { 'Content-Type': 'application/json' } });
  return res.json('id');
}

function login(username) {
  const res = http.post(`${BASE}/login`, JSON.stringify({ username, password: PASSWORD }),
    { headers: { 'Content-Type': 'application/json' } });
  return res.json('token');
}

function befriend(token, userID) {
  http.post(`${BASE}/friend/add`, JSON.stringify({ user_id: userID }), {
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
  });
}

export function setup() {
  const s = Date.now();
  const a = `ws_a_${s}`;
  const b = `ws_b_${s}`;
  const c = `ws_c_${s}`;
  const ids = { a: register(a), b: register(b), c: register(c) };
  const tokens = { a: login(a), b: login(b), c: login(c) };
  befriend(tokens.b, ids.a); // b -> a
  return { ids, tokens };
}

function createPost(token, text) {
  const res = http.post(`${BASE}/post/create`, JSON.stringify({ text }), {
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
  });
  return res.json('id');
}

export default function (data) {
  const text = `live ${Date.now()}`;
  let received = null;

  ws.connect(`${WS}/post/feed/posted?token=${data.tokens.b}`, {}, function (socket) {
    socket.on('open', () => {
      createPost(data.tokens.a, text);
      socket.setTimeout(() => socket.close(), 5000);
    });
    socket.on('message', (msg) => {
      received = msg;
      socket.close();
    });
  });

  check(received, {
    'friend receives the event': (m) => m !== null,
    'event carries the post text': (m) => m !== null && JSON.parse(m).postText === text,
    'event carries the author': (m) => m !== null && JSON.parse(m).author_user_id === data.ids.a,
  });

  // C is not a friend of A: the channel must be silent.
  let strangerReceived = null;
  const silentText = `silent ${Date.now()}`;
  ws.connect(`${WS}/post/feed/posted?token=${data.tokens.c}`, {}, function (socket) {
    socket.on('open', () => {
      createPost(data.tokens.a, silentText);
      socket.setTimeout(() => socket.close(), 3000);
    });
    socket.on('message', (msg) => {
      strangerReceived = msg;
    });
  });

  check(strangerReceived, {
    'a non-friend receives nothing': (m) => m === null,
  });

  // The token can also be passed in the Authorization header.
  let headerReceived = null;
  const headerText = `header ${Date.now()}`;
  ws.connect(`${WS}/post/feed/posted`, { headers: { Authorization: `Bearer ${data.tokens.b}` } }, function (socket) {
    socket.on('open', () => {
      createPost(data.tokens.a, headerText);
      socket.setTimeout(() => socket.close(), 5000);
    });
    socket.on('message', (msg) => {
      headerReceived = msg;
      socket.close();
    });
  });

  check(headerReceived, {
    'bearer header is accepted': (m) => m !== null && JSON.parse(m).postText === headerText,
  });

  // An invalid token must be rejected.
  const bad = ws.connect(`${WS}/post/feed/posted?token=nope`, {}, function () {});
  check(bad, { 'invalid token is rejected': (r) => r.status === 401 });
}
