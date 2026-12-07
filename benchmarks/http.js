import http from 'k6/http'
import { Counter, Rate, Trend } from 'k6/metrics'

const failures = new Rate('bench_failed')
const requests = new Counter('bench_requests')
const latency = new Trend('bench_latency', true)

export const options = {
  scenarios: {
    steady: {
      executor: 'constant-arrival-rate',
      rate: Number(__ENV.BENCH_RATE),
      timeUnit: '1s',
      duration: __ENV.BENCH_DURATION,
      preAllocatedVUs: Number(__ENV.BENCH_VUS),
      maxVUs: Number(__ENV.BENCH_MAX_VUS),
      gracefulStop: __ENV.BENCH_TIMEOUT,
    },
  },
  summaryTrendStats: ['avg', 'p(95)', 'p(99)'],
  maxRedirects: 0,
  discardResponseBodies: true,
}

export default function () {
  const target = __ENV.BENCH_URL
  const params = { timeout: __ENV.BENCH_TIMEOUT, tags: { name: 'http' } }
  let result
  let ok
  if (__ENV.BENCH_MIXED === '1') {
    const id = 1 + Math.floor(Math.random() * Number(__ENV.BENCH_ROWS))
    const write = Math.random() * 100 < Number(__ENV.BENCH_WRITE_PERCENT)
    const route = write ? __ENV.BENCH_WRITE_PATH : __ENV.BENCH_READ_PATH
    params.responseType = 'text'
    params.tags.name = write ? 'write' : 'read'
    const path = route.replaceAll('{id}', String(id))
    result = write ? http.post(target + path, null, params) : http.get(target + path, params)
    try {
      const item = result.json()
      ok = result.status === 200 && item.id === id && Number.isSafeInteger(item.version) &&
        (write ? item.version > 0 : typeof item.payload === 'string')
    } catch {
      ok = false
    }
  } else {
    if (__ENV.BENCH_EXPECT_BODY === "1") params.responseType = "text"
    result = http.get(target + __ENV.BENCH_HTTP_PATH, params)
    ok = result.status >= 200 && result.status < 300
    if (__ENV.BENCH_EXPECT_BODY === '1') {
      try {
        ok = ok && result.json('message') === 'server-bench'
      } catch {
        ok = false
      }
    }
  }
  requests.add(1)
  failures.add(!ok)
  latency.add(result.timings.duration)
}

export function handleSummary(data) {
  const metrics = {}
  for (const name of ['bench_requests', 'bench_failed', 'bench_latency', 'dropped_iterations']) {
    if (data.metrics[name]) metrics[name] = data.metrics[name].values
  }
  return { 'k6-summary.json': JSON.stringify(metrics, null, 2) }
}
