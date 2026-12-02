import http from 'k6/http';
import { check } from 'k6';
import { Trend, Counter } from 'k6/metrics';

// Write benchmark for the sharded dialog store (ДЗ-5).
//
// Each VU is one sender. Peers rotate through a range so that messages land on
// many different dialogs — and therefore on many different virtual shards.
// Running the same script with one physical shard and with three shows the
// horizontal write scaling.
//
// Expects the users from cmd/seed (user%07d, password password123).

const BASE_URL = __ENV.BASE_URL || 'http://127.0.0.1:8080';
const PASSWORD = __ENV.PASSWORD || 'password123';
const FIRST_USER = Number(__ENV.FIRST_USER || 1);
const PEER_BASE = Number(__ENV.PEER_BASE || 500000);
const PEER_RANGE = Number(__ENV.PEER_RANGE || 5000);
const VUS = Number(__ENV.VUS || 10);
const DURATION = __ENV.DURATION || '20s';
const RAMP = Number(__ENV.RAMP || 5);

const sendLatency = new Trend('send_latency', true);
const sendOK = new Counter('send_ok');
const sendFail = new Counter('send_fail');

export const options = {
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  scenarios: {
    send: RAMP > 0
      ? {
          executor: 'ramping-vus',
          startVUs: 0,
          stages: [
            { duration: `${RAMP}s`, target: VUS },
            { duration: DURATION, target: VUS },
          ],
          gracefulRampDown: '5s',
        }
      : {
          executor: 'constant-vus',
          vus: VUS,
          duration: DURATION,
          gracefulStop: '5s',
        },
  },
};

function usernameFor(vu) {
  return `user${String(FIRST_USER + vu).padStart(7, '0')}`;
}

export function setup() {
  const tokens = [];
  for (let i = 0; i < VUS; i++) {
    const username = usernameFor(i);
    const res = http.post(
      `${BASE_URL}/login`,
      JSON.stringify({ username, password: PASSWORD }),
      { headers: { 'Content-Type': 'application/json' } },
    );
    if (res.status !== 200) {
      throw new Error(`login ${username}: ${res.status} ${res.body}`);
    }
    tokens.push(res.json('token'));
  }
  return { tokens };
}

export default function (data) {
  const token = data.tokens[__VU - 1];
  const peer = PEER_BASE + ((__ITER + __VU * 7919) % PEER_RANGE);
  const body = JSON.stringify({ text: `load ${__VU}-${__ITER}` });

  const res = http.post(`${BASE_URL}/dialog/${peer}/send`, body, {
    headers: {
      Authorization: `Bearer ${token}`,
      'Content-Type': 'application/json',
    },
    tags: { name: 'POST /dialog/{id}/send' },
  });

  sendLatency.add(res.timings.duration);
  const ok = check(res, { 'status 200': (r) => r.status === 200 });
  if (ok) {
    sendOK.add(1);
  } else {
    sendFail.add(1);
  }
}
