// Full-chain load test: many users, keys and sessions over the cores of
// NODES, the upstream being next/deploy/mock-upstream (../README.md section 5).
// chain/run.sh starts it; by hand:
//
//   k6 run -e NODES=http://127.0.0.1:21081,http://127.0.0.1:21082 -e SCENARIO=a -e RPM=5000 k6/chain.js
//
// One run is one level: RAMP seconds up to RPM (every running session gets its
// binding there), then HOLD seconds, which alone the hold_* metrics cover.
//
// Environment:
//   NODES          gateway base URLs, one picked at random per request (required)
//   SCENARIO       a | b | c | d: which keys of chain/fixture.sql (default a)
//   USERS          users of the fixture (default 2000)
//   RPM RAMP HOLD  level and seconds (default 5000, 20, 60)
//   SESSION_SHARE  share of requests with a session (default 0.8)
//   TURNS          requests per session (default 6), SESSION_GAP seconds apart (default 10)
//   STREAM_SHARE   share of streamed requests (default 0.8)
//   MEDIAN_MS      median time to the first upstream byte (default 800, log-normal, sigma 0.5)
//   CHUNKS CHUNK_MS  text deltas of a stream and the pause between events (default 20, 50)
//   BODY_BYTES     size of the prompt (default 2000)
//   TIMEOUT        client timeout in seconds (default 60)
//   MAX_VUS        ceiling of concurrent requests (default 8 s of the level, at least 200)
//   OUT            file of the JSON summary (default stdout)
import http from 'k6/http'
import exec from 'k6/execution'
import { Counter, Gauge, Trend } from 'k6/metrics'

const env = (k, d) => (__ENV[k] === undefined || __ENV[k] === '' ? d : __ENV[k])
const num = (k, d) => Number(env(k, d))
const NODES = env('NODES', '').split(',').filter(Boolean)
if (NODES.length === 0) throw new Error('NODES is required')
const SCENARIO = env('SCENARIO', 'a')
const USERS = num('USERS', 2000)
const RPM = num('RPM', 5000)
const RAMP = num('RAMP', 20)
const HOLD = num('HOLD', 60)
const SESSION_SHARE = num('SESSION_SHARE', 0.8)
const TURNS = num('TURNS', 6)
const SESSION_GAP = num('SESSION_GAP', 10)
const STREAM_SHARE = num('STREAM_SHARE', 0.8)
const MEDIAN_MS = num('MEDIAN_MS', 800)
const CHUNKS = num('CHUNKS', 20)
const CHUNK_MS = num('CHUNK_MS', 50)
const TIMEOUT = num('TIMEOUT', 60)
const MODEL = env('MODEL', 'claude-loadtest')
// Events of a stream of the mock: CHUNKS deltas and six others, a pause after each.
const STREAM_MS = (CHUNKS + 6) * CHUNK_MS

const rate = RPM / 60
const maxVUs = num('MAX_VUS', Math.max(200, Math.ceil(rate * 8)))
// Sessions open at once: each comes back every SESSION_GAP seconds.
const OPEN = Math.max(1, Math.round(rate * SESSION_SHARE * SESSION_GAP))
const PROMPT = 'lorem ipsum dolor sit amet consectetur adipiscing elit '.repeat(Math.ceil(num('BODY_BYTES', 2000) / 55)).slice(0, num('BODY_BYTES', 2000))

export const options = {
  scenarios: {
    level: {
      executor: 'ramping-arrival-rate', startRate: 0, timeUnit: '1m', gracefulStop: TIMEOUT + 5 + 's',
      preAllocatedVUs: Math.min(maxVUs, Math.max(100, Math.ceil(rate * 3.5))), maxVUs,
      stages: [{ target: RPM, duration: RAMP + 's' }, { target: RPM, duration: HOLD + 's' }]
    }
  },
  discardResponseBodies: true,
  summaryTrendStats: ['avg', 'min', 'p(50)', 'p(90)', 'p(95)', 'p(99)', 'max']
}

const started = new Counter('started')
const complete = new Counter('complete') // 200 and the whole answer arrived: one successful usage row
const truncated = new Counter('truncated') // 200, cut short
const holdStarted = new Counter('hold_started')
const holdComplete = new Counter('hold_complete') // finished inside the hold
const status = {} // status_<code>, 0 = no answer (timeout, connection)
for (const s of [0, 200, 400, 401, 402, 403, 404, 429, 499, 500, 502, 503, 504, 529]) status[s] = new Counter('status_' + s)
const statusOther = new Counter('status_other')
// Added by the gateway: measured by the client minus what the mock was asked to take.
const addedFirst = new Trend('hold_added_first_byte_ms', true)
const addedTotal = new Trend('hold_added_total_ms', true)
const addedSticky = new Trend('hold_added_first_byte_turn2_ms', true)
const addedFresh = new Trend('hold_added_first_byte_unbound_ms', true)
const rerouted = new Counter('rerouted')
const startEpoch = new Gauge('start_epoch_ms') // when the ramp began, for chain/report.py
const errorMs = new Trend('hold_error_ms', true)

function delay() {
  const z = Math.sqrt(-2 * Math.log(Math.random() || 1e-9)) * Math.cos(2 * Math.PI * Math.random())
  return Math.max(50, Math.min(20000, Math.round(MEDIAN_MS * Math.exp(0.5 * z))))
}

/** The session of the n-th session request: OPEN slots visited in turn, each slot's session ending after TURNS visits, at a different visit from slot to slot. */
function sessionOf(n) {
  const slot = n % OPEN
  const visit = Math.floor(n / OPEN)
  const age = visit + (slot % TURNS)
  return { visit, id: slot + '-' + Math.floor(age / TURNS), user: slot, first: visit === 0 || age % TURNS === 0 }
}

const pad = (n) => String(n).padStart(37, '0') // 40 characters with lt<scenario>, as the core generates them

export default function () {
  const n = exec.scenario.iterationInTest
  // Deterministic split, so the session counter advances evenly.
  const k = Math.floor(n * SESSION_SHARE)
  const session = Math.floor((n + 1) * SESSION_SHARE) > k ? sessionOf(k) : null
  const user = (session ? session.user * 7 : Math.floor(Math.random() * USERS)) % USERS
  const stream = Math.random() < STREAM_SHARE
  const first = delay()
  const metadata = { mock_delay_ms: stream ? first : first + STREAM_MS }
  if (stream) {
    metadata.mock_chunks = CHUNKS
    metadata.mock_chunk_delay_ms = CHUNK_MS
  }
  if (session) metadata.user_id = 'user_lt_account__session_' + exec.scenario.startTime + '-' + session.id
  const key = 'sk-s2a-lt' + SCENARIO + pad(user + 1)
  const body = JSON.stringify({ model: MODEL, stream, max_tokens: 64, metadata, messages: [{ role: 'user', content: n + ' ' + PROMPT }] })
  // Recorded as usage_logs.client_request_id: waits.sql follows a session by it.
  const rid = session ? 's' + session.id + '.' + session.visit : 'n' + n
  const at = Date.now() - exec.scenario.startTime
  const hold = at >= RAMP * 1000 && at < (RAMP + HOLD) * 1000
  started.add(1)
  if (n === 0) startEpoch.add(exec.scenario.startTime)
  if (hold) holdStarted.add(1)
  const send = (node) => http.post(NODES[node] + '/v1/messages', body, {
    headers: { 'content-type': 'application/json', 'x-api-key': key, 'anthropic-version': '2023-06-01', 'x-request-id': rid },
    responseType: 'text', timeout: TIMEOUT + 's'
  })
  const node = Math.floor(Math.random() * NODES.length)
  let res = send(node)
  // A node that is gone (connection refused) or draining takes nothing: go to
  // the next one, as a load balancer does. A request cut short is not repeated.
  if (NODES.length > 1 && (res.error_code === 1212 || (res.status === 503 && String(res.body || '').includes('node is draining')))) {
    rerouted.add(1)
    res = send((node + 1) % NODES.length)
  }
  ;(status[res.status] || statusOther).add(1)
  const ok = res.status === 200 && String(res.body || '').includes(stream ? 'event: message_stop' : '"stop_reason"')
  const end = Date.now() - exec.scenario.startTime
  if (ok) {
    complete.add(1)
    if (end >= RAMP * 1000 && end < (RAMP + HOLD) * 1000) holdComplete.add(1)
  } else if (res.status === 200) truncated.add(1)
  if (!hold) return
  if (!ok) {
    errorMs.add(res.timings.duration)
    return
  }
  const added = res.timings.waiting - metadata.mock_delay_ms
  addedFirst.add(added)
  addedTotal.add(res.timings.duration - first - STREAM_MS)
  if (session && !session.first) addedSticky.add(added)
  else addedFresh.add(added)
}

export function handleSummary(data) {
  const out = { config: { scenario: SCENARIO, rpm: RPM, ramp: RAMP, hold: HOLD, open_sessions: OPEN, max_vus: maxVUs, session_share: SESSION_SHARE, turns: TURNS, session_gap: SESSION_GAP, stream_share: STREAM_SHARE, median_ms: MEDIAN_MS, stream_ms: STREAM_MS, body_bytes: PROMPT.length } }
  for (const [name, m] of Object.entries(data.metrics)) out[name] = m.values.count !== undefined && m.type === 'counter' ? m.values.count : m.values
  return { [env('OUT', 'stdout')]: JSON.stringify(out, null, 1) + '\n' }
}
