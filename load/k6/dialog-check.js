import http from 'k6/http';
import { check } from 'k6';

// Функциональная проверка API диалогов без bash: useful when the shell is
// unavailable, and a quick alternative to load/dialog-smoke.sh.
//
//   k6 run load/k6/dialog-check.js

export const options = { vus: 1, iterations: 1 };

const BASE = __ENV.BASE_URL || 'http://localhost:8080';
const PASSWORD = __ENV.PASSWORD || 'password123';

function register(username) {
  const res = http.post(`${BASE}/user/register`, JSON.stringify({
    username, password: PASSWORD, first_name: 'C', last_name: 'H',
    birth_date: '1990-01-01', gender: 'other', interests: [], city: 'M',
  }), { headers: { 'Content-Type': 'application/json' } });
  return res.json('id');
}

function login(username) {
  const res = http.post(`${BASE}/login`, JSON.stringify({
    username, password: PASSWORD,
  }), { headers: { 'Content-Type': 'application/json' } });
  return res.json('token');
}

export function setup() {
  const s = Date.now();
  const a = `chk_a_${s}`;
  const b = `chk_b_${s}`;
  const aID = register(a);
  const bID = register(b);
  return { aID, bID, aToken: login(a), bToken: login(b) };
}

export default function (d) {
  const ah = { headers: { Authorization: `Bearer ${d.aToken}`, 'Content-Type': 'application/json' } };
  const bh = { headers: { Authorization: `Bearer ${d.bToken}`, 'Content-Type': 'application/json' } };

  const empty = http.get(`${BASE}/dialog/${d.bID}/list`, ah);
  check(empty, {
    'empty dialog is 200': (r) => r.status === 200,
    'empty dialog is []': (r) => JSON.stringify(r.json()) === '[]',
  });

  const s1 = http.post(`${BASE}/dialog/${d.bID}/send`, JSON.stringify({ text: 'первое' }), ah);
  check(s1, { 'send 200': (r) => r.status === 200 });

  const s2 = http.post(`${BASE}/dialog/${d.aID}/send`, JSON.stringify({ text: 'второе' }), bh);
  check(s2, { 'reverse send 200': (r) => r.status === 200 });

  const bad = http.post(`${BASE}/dialog/${d.bID}/send`, JSON.stringify({ text: '  ' }), ah);
  check(bad, { 'empty text is 400': (r) => r.status === 400 });

  const noauth = http.post(`${BASE}/dialog/${d.bID}/send`, JSON.stringify({ text: 'x' }),
    { headers: { 'Content-Type': 'application/json' } });
  check(noauth, { 'no token is 401': (r) => r.status === 401 });

  const listA = http.get(`${BASE}/dialog/${d.bID}/list`, ah);
  const listB = http.get(`${BASE}/dialog/${d.aID}/list`, bh);
  check(listA, {
    'two messages': (r) => r.json().length === 2,
    'order oldest first': (r) => r.json()[0].text === 'первое',
    'same view both sides': (r) => JSON.stringify(r.json()) === JSON.stringify(listB.json()),
  });

  const self = http.get(`${BASE}/dialog/${d.aID}/list`, ah);
  check(self, { 'self dialog is empty': (r) => r.json().length === 0 });

  const shards = http.get(`${BASE}/admin/dialog/shards`, ah);
  check(shards, {
    'shard map 200': (r) => r.status === 200,
    'three nodes': (r) => r.json().status.physical_shards.length === 3,
    '1024 virtual shards': (r) => r.json().status.virtual_shards === 1024,
  });
}
