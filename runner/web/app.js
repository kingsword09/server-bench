'use strict'

const el = id => document.getElementById(id)
const sceneNames = { http: 'Go HTTP', 'pg-read': 'PostgreSQL 点查', 'pg-write': 'PostgreSQL 读写', mixed: 'Go + PostgreSQL' }
const states = { preparing: '准备中', warming: '预热中', running: '运行中', passed: '通过', failed: '未通过', error: '运行异常', cancelled: '已停止' }
const running = status => ['preparing', 'warming', 'running'].includes(status)
const postgres = scene => scene?.startsWith('pg-')
const fmt = (value, digits = 2) => value == null ? '—' : Number(value).toLocaleString('zh-CN', { maximumFractionDigits: digits })
const localTime = value => new Date(value).toLocaleString('zh-CN', { hour12: false })
let config, current, reports = [], previousID, editing, latestView = 'run', busy = false

function node(tag, text, className) {
  const result = document.createElement(tag)
  if (text != null) result.textContent = text
  if (className) result.className = className
  return result
}

async function api(path, method = 'GET', body) {
  const options = { method }
  if (body != null) {
    options.headers = { 'Content-Type': 'application/json' }
    options.body = JSON.stringify(body)
  }
  const response = await fetch('/api/' + path, options)
  if (response.status === 204) return
  if (!response.ok) {
    const details = await response.json().catch(() => ({}))
    throw new Error(details.error || '请求失败 (' + response.status + ')')
  }
  return response.json()
}

function notify(message) {
  const notice = el('notice')
  notice.hidden = !message
  notice.textContent = message || ''
}

function selectOptions(select, entries, fallback) {
  const previous = select.value
  select.replaceChildren(...entries.map(([value, title]) => new Option(title, value)))
  if (entries.some(entry => entry[0] === previous)) select.value = previous
  else if (fallback && entries.some(entry => entry[0] === fallback)) select.value = fallback
}

function showView(id) {
  latestView = id
  for (const branch of ['run', 'compare', 'targets']) el(branch).hidden = branch !== id
  for (const button of document.querySelectorAll('[data-view]')) {
    if (button.dataset.view === id) button.setAttribute('aria-current', 'page')
    else button.removeAttribute('aria-current')
  }
  notify()
  if (id === 'run') drawChart()
  if (id === 'compare') drawComparison()
}

function syncConfig() {
  const targets = (config.targets || []).map(t => [t.id, t.name])
  selectOptions(el('run-target'), targets.length ? targets : [['', '请先添加目标']])
  const { targets: ignored, ...settings } = config
  el('settings-json').value = JSON.stringify(settings, null, 2)
  renderTargets()
  renderRunForm()
}

function renderRunForm() {
  const t = config?.targets?.find(target => target.id === el('run-target').value)
  const choices = Object.entries(sceneNames).filter(([scene]) => !t || (postgres(scene) ? t.pgHost : t.httpUrl))
  selectOptions(el('run-scene'), choices)
  const scene = el('run-scene').value
  selectOptions(el('run-profile'), (config?.profiles || []).map(p => {
    const name = p.id === 'smoke' ? '快速验收' : p.id
    return [p.id, name + ' · ' + (postgres(scene) ? p.clients + ' 客户端' : p.rps + ' RPS')]
  }))
  const profile = config?.profiles.find(p => p.id === el('run-profile').value)
  const meta = el('run-meta')
  if (!t) {
    const link = node('a', '添加目标')
    link.href = '#targets'
    link.addEventListener('click', e => { e.preventDefault(); showView('targets'); editTarget() })
    meta.replaceChildren(link)
  } else if (profile) {
    const duration = profile.seconds >= 60 && profile.seconds % 60 === 0 ? profile.seconds / 60 + ' 分钟' : profile.seconds + ' 秒'
    meta.textContent = '预热 ' + profile.warmup + ' 秒 · 正式采样 ' + duration + ' · P95 ≤ ' + profile.p95Ms + ' ms · 失败率 ≤ ' + profile.errorPercent + '%'
  }
  el('start').disabled = !t || !scene || busy || running(current?.report?.status)
}

function renderRun() {
  const report = current?.report
  const samples = current?.samples || []
  const latest = samples.at(-1)
  const active = running(report?.status)
  const stat = el('run-status')
  stat.textContent = states[report?.status] || '待运行'
  stat.className = 'pill ' + (report?.status || '')
  el('stop').hidden = !active
  el('stop').disabled = busy
  const scene = report?.scene || el('run-scene').value
  const pg = postgres(scene)
  const summary = report?.summary
  const value = active ? latest : summary
  const latency = active ? latest?.latencyMs : summary?.p95Ms
  const target = report?.profile || config?.profiles.find(p => p.id === el('run-profile').value)
  const rows = [
    [pg ? '数据库并发' : '目标速率', target ? (pg ? target.clients + ' 客户端' : target.rps + ' RPS') : '—'],
    [pg ? '实际吞吐 · TPS' : '实际吞吐 · RPS', fmt(value?.throughput)],
    [pg && active ? '平均延迟 · ms' : 'P95 延迟 · ms', fmt(latency)],
    ['失败率', value?.errorPercent == null ? '—' : fmt(value.errorPercent, 3) + '%'],
  ]
  el('cards').replaceChildren(...rows.map(([name, metric]) => {
    const card = node('div', null, 'metric')
    card.append(node('span', name), node('strong', metric))
    return card
  }))
  const note = ['每 5 秒采样']
  if (report) {
    note.push(report.target.name, sceneNames[report.scene], report.profile.id)
    if (report.message) note.push(report.message)
  }
  el('chart-note').textContent = note.join(' · ')
  renderRunForm()
  drawChart()
}

function metricInfo(key) {
  if (key === 'heap_bytes') return [1024 * 1024, 'MiB']
  if (key === 'throughput') return [1, postgres(current?.report?.scene) ? 'TPS' : 'RPS']
  if (key === 'latencyMs' || key === 'pool_wait_ms') return [1, 'ms']
  if (key === 'errorPercent' || key === 'cpu_percent') return [1, '%']
  return [1, '']
}

function drawChart() {
  if (latestView !== 'run') return
  const canvas = el('chart')
  const context = canvas.getContext('2d')
  const { width, height } = canvas.getBoundingClientRect()
  const scale = window.devicePixelRatio
  canvas.width = width * scale
  canvas.height = height * scale
  context.scale(scale, scale)
  el('chart-tooltip').hidden = true
  canvas.onmousemove = null
  const key = el('chart-metric').value
  const [divisor, unit] = metricInfo(key)
  const samples = (current?.samples || []).map(s => {
    const value = s[key] ?? s.telemetry?.[key]
    return [s.seconds, value == null ? null : value / divisor]
  })
  const points = samples.filter(([, value]) => value != null)
  el('chart-empty').hidden = points.length > 0
  el('chart-empty').textContent = current?.report ? '暂无此指标样本' : '开始压测后显示曲线'
  if (points.length === 0 || width < 90) return
  const left = 51, right = width - 13, top = 13, bottom = height - 27
  const minTime = Math.min(samples[0][0], points[0][0])
  const span = Math.max(5, samples.at(-1)[0] - minTime)
  const maxValue = Math.max(0.001, ...points.map(point => point[1])) * 1.12
  const x = time => left + (right - left) * (time - minTime) / span
  const y = value => bottom - (bottom - top) * value / maxValue
  context.font = '11px system-ui'
  context.fillStyle = '#536862'
  context.strokeStyle = '#e0e9e3'
  context.lineWidth = 1
  for (let i = 0; i <= 4; i++) {
    const value = maxValue * i / 4
    const line = y(value)
    context.beginPath()
    context.moveTo(left, line)
    context.lineTo(right, line)
    context.stroke()
    context.textAlign = 'right'
    context.fillText(fmt(value, 3), left - 7, line + 4)
    context.textAlign = i === 4 ? 'right' : i === 0 ? 'left' : 'center'
    context.fillText(fmt(minTime + span * i / 4, 0) + ' 秒', left + (right - left) * i / 4, height - 7)
  }
  context.strokeStyle = '#158369'
  context.fillStyle = '#158369'
  context.lineWidth = 2
  context.beginPath()
  let started = false
  for (const [time, value] of samples) {
    if (value == null) started = false
    else if (started) context.lineTo(x(time), y(value))
    else { context.moveTo(x(time), y(value)); started = true }
  }
  context.stroke()
  const [time, value] = points.at(-1)
  context.beginPath()
  context.arc(x(time), y(value), 3.2, 0, Math.PI * 2)
  context.fill()
  canvas.onmousemove = event => {
    const point = points.reduce((best, next) => Math.abs(x(next[0]) - event.offsetX) < Math.abs(x(best[0]) - event.offsetX) ? next : best)
    const tooltip = el('chart-tooltip')
    tooltip.textContent = fmt(point[0], 0) + ' 秒 · ' + fmt(point[1], 3) + ' ' + unit
    tooltip.hidden = false
    tooltip.style.left = Math.max(0, Math.min(event.offsetX + 9, width - tooltip.offsetWidth)) + 'px'
    tooltip.style.top = Math.max(0, y(point[1]) - 26) + 'px'
  }
  canvas.onmouseleave = () => { el('chart-tooltip').hidden = true }
}

function table(headers, rows) {
  const wrap = node('div', null, 'table-wrap')
  const result = node('table')
  const head = node('thead')
  const headRow = node('tr')
  for (const text of headers) {
    const cell = node('th', text)
    cell.scope = 'col'
    headRow.append(cell)
  }
  head.append(headRow)
  const body = node('tbody')
  for (const row of rows) {
    const tr = node('tr')
    for (const value of row) {
      const cell = node('td')
      cell.append(value instanceof Node ? value : String(value))
      tr.append(cell)
    }
    body.append(tr)
  }
  result.append(head, body)
  wrap.append(result)
  return wrap
}

function reportLink(report) {
  const link = node('a', 'HTML')
  link.href = '/reports/' + encodeURIComponent(report.id) + '/report.html'
  link.target = '_blank'
  link.rel = 'noopener'
  return link
}

function renderHistory() {
  const history = el('history')
  if (reports.length === 0) {
    history.replaceChildren(node('p', '还没有保存的压测结果。', 'empty'))
    return
  }
  history.replaceChildren(table(['设备', '场景', '档位', '开始时间', '实际吞吐', 'P95 (ms)', '状态', '报告'], reports.map(r => [
    r.target.name, sceneNames[r.scene], r.profile.id, localTime(r.started),
    fmt(r.summary.throughput) + (postgres(r.scene) ? ' TPS' : ' RPS'),
    fmt(r.summary.p95Ms), node('span', states[r.status], 'pill ' + r.status), reportLink(r),
  ])))
}

function comparable(r) {
  const p = r.profile
  const intervals = [p.id, p.seconds, p.warmup, p.p95Ms, p.errorPercent, r.revision, r.toolVersion]
  if (postgres(r.scene)) return JSON.stringify([...intervals, p.clients, p.minTps, r.rows, r.pgSample])
  if (r.scene === 'mixed') {
    intervals.push(r.rows, r.writePercent, r.target.readPath || '/items/{id}', r.target.writePath || '/items/{id}')
  } else intervals.push(r.target.httpPath || '/http', !r.target.httpPath)
  return JSON.stringify([...intervals, p.rps, p.maxVUs, p.minSuccess, r.httpTimeout])
}

function drawComparison() {
  const complete = reports.filter(r => ['passed', 'failed'].includes(r.status))
  const labels = new Map(complete.map(r => [r.target.id, r.target.name]))
  const choices = [['', '请选择设备'], ...labels]
  selectOptions(el('compare-a'), choices)
  selectOptions(el('compare-b'), choices)
  if (!el('compare-a').value && labels.size) el('compare-a').selectedIndex = 1
  if (!el('compare-b').value && labels.size > 1) el('compare-b').selectedIndex = 2
  const first = el('compare-a').value, second = el('compare-b').value, scene = el('compare-scene').value
  const dest = el('compare-result')
  if (!first || !second || first === second) {
    dest.replaceChildren(node('p', '先为两台不同的设备保存同一场景的完整结果。', 'empty'))
    return
  }
  const latest = id => {
    const byProfile = new Map()
    for (const r of complete) {
      const key = comparable(r)
      if (r.target.id === id && r.scene === scene && !byProfile.has(key)) byProfile.set(key, r)
    }
    return byProfile
  }
  const a = latest(first), b = latest(second)
  const pairs = [...a].filter(([key]) => b.has(key)).map(([key, report]) => [report, b.get(key)])
  const pg = postgres(scene)
  const load = r => pg ? r.profile.clients : r.profile.rps
  const unit = pg ? 'TPS' : 'RPS'
  pairs.sort((left, right) => load(left[0]) - load(right[0]))
  if (pairs.length === 0) {
    dest.replaceChildren(node('p', '这两台设备暂无条件一致的结果。', 'empty'))
    return
  }
  const metric = el('compare-metric').value
  const barUnit = metric === 'throughput' ? unit : 'ms'
  const maximum = Math.max(0.001, ...pairs.flat().map(r => r.summary[metric] ?? 0))
  const bars = node('div', null, 'bars')
  const rows = []
  for (const pair of pairs) {
    const [one] = pair
    const tier = one.profile.id + ' · ' + load(one) + (pg ? ' 客户端' : ' RPS') + ' · ' + one.profile.seconds + ' 秒'
    bars.append(node('div', tier, 'bar-heading'))
    for (const [i, r] of pair.entries()) {
      const barRow = node('div', null, 'bar-row')
      const track = node('div', null, 'bar-track')
      const bar = node('div', null, i === 0 ? 'bar' : 'bar second')
      bar.style.width = ((r.summary[metric] ?? 0) / maximum) * 100 + '%'
      track.append(bar)
      barRow.append(node('span', r.target.name), track, node('span', fmt(r.summary[metric]) + ' ' + barUnit))
      bars.append(barRow)
      rows.push([tier, r.target.name, fmt(r.summary.throughput), fmt(r.summary.p95Ms), fmt(r.summary.p99Ms),
        fmt(r.summary.errorPercent, 3), pg ? '—' : fmt(r.summary.dropped, 0), states[r.status], reportLink(r)])
    }
  }
  const best = [first, second].map((id, i) => {
    const values = pairs.map(pair => pair[i]).filter(r => r.status === 'passed').map(load)
    return labels.get(id) + ' ' + (values.length ? Math.max(...values) + (pg ? ' 客户端' : ' RPS') : '暂无通过档位')
  })
  dest.replaceChildren(node('p', '最高通过档位 · ' + best.join(' · '), 'muted'), bars,
    table(['档位', '设备', '吞吐 (' + unit + ')', 'P95 (ms)', 'P99 (ms)', '失败率 (%)', '未启动', '状态', '报告'], rows))
}

function renderTargets() {
  const targetList = el('target-list')
  targetList.replaceChildren()
  for (const t of config.targets || []) {
    const card = node('article', null, 'target-card')
    const title = node('div', null, 'section-title')
    const button = node('button', '编辑')
    button.type = 'button'
    button.addEventListener('click', () => editTarget(t))
    title.append(node('h2', t.name), button)
    card.append(title)
    if (t.network) card.append(node('p', t.network))
    if (t.httpUrl) card.append(node('p', t.httpUrl))
    if (t.pgHost) card.append(node('p', t.pgHost + ':' + t.pgPort + ' / ' + t.pgDatabase))
    const check = node('button', '检查连接')
    check.type = 'button'
    const result = node('div', null, 'target-check')
    result.setAttribute('role', 'status')
    check.addEventListener('click', handle(async () => {
      check.disabled = true
      result.textContent = '正在检查连接…'
      try {
        const tests = await api('check', 'POST', { target: t.id })
        result.replaceChildren(...tests.map(test => {
          const detail = test.service + (test.ok ? ' · 通过 · ' : ' · 未通过 · ') + test.message
          return node('p', detail, test.ok ? 'check-ok' : 'check-failed')
        }))
      } catch (err) {
        result.textContent = err.message
      } finally {
        check.disabled = false
      }
    }))
    card.append(check, result)
    targetList.append(card)
  }
}

function editTarget(target) {
  const form = el('target-form')
  const entry = target || { pgPort: 5432, pgDatabase: 'server_bench', pgUser: 'server_bench', pgSslMode: 'disable', telemetry: true }
  editing = target?.id
  form.reset()
  for (const input of form.elements) {
    if (!input.name) continue
    if (input.type === 'checkbox') input.checked = !!entry[input.name]
    else input.value = entry[input.name] ?? ''
  }
  form.elements.namedItem('id').readOnly = !!editing
  el('editor-title').textContent = editing ? '编辑 ' + target.name : '添加目标'
  el('delete-target').hidden = !editing
  form.hidden = false
  form.elements.namedItem('name').focus()
}

async function refreshReports() {
  reports = await api('reports')
  renderHistory()
  if (latestView === 'compare') drawComparison()
}

async function poll() {
  try {
    current = await api('current')
    renderRun()
    const report = current?.report
    if (report && !running(report.status) && previousID !== report.id) {
      await refreshReports()
      previousID = report.id
    }
  } catch (err) {
    notify(err.message)
  }
}

function handle(action) {
  return async event => {
    event?.preventDefault()
    notify()
    try { await action(event) } catch (err) { notify(err.message) }
  }
}

for (const button of document.querySelectorAll('[data-view]')) button.addEventListener('click', () => showView(button.dataset.view))
for (const id of ['run-target', 'run-scene', 'run-profile']) el(id).addEventListener('change', renderRun)
for (const id of ['compare-a', 'compare-b', 'compare-scene', 'compare-metric']) el(id).addEventListener('change', drawComparison)
selectOptions(el('compare-scene'), Object.entries(sceneNames))
el('chart-metric').addEventListener('change', drawChart)
window.addEventListener('resize', drawChart)
el('refresh').addEventListener('click', handle(refreshReports))
el('new-target').addEventListener('click', () => editTarget())
el('cancel-edit').addEventListener('click', () => { el('target-form').hidden = true })
el('run-form').addEventListener('submit', handle(async () => {
  if (busy) return
  busy = true
  renderRun()
  try {
    const report = await api('current', 'POST', { target: el('run-target').value, scene: el('run-scene').value, profile: el('run-profile').value })
    current = { report, samples: [] }
  } finally {
    busy = false
    renderRun()
  }
}))
el('stop').addEventListener('click', handle(async () => {
  busy = true
  renderRun()
  try { await api('current', 'DELETE') } finally { busy = false; renderRun() }
}))
el('target-form').addEventListener('submit', handle(async () => {
  const form = new FormData(el('target-form'))
  const target = Object.fromEntries(form.entries())
  target.telemetry = form.has('telemetry')
  target.pgPort = Number(target.pgPort)
  const targets = (config.targets || []).filter(t => t.id !== editing)
  if (!editing && targets.some(t => t.id === target.id)) throw new Error('目标 ID 已存在')
  targets.push(target)
  config = await api('config', 'PUT', { ...config, targets })
  el('target-form').hidden = true
  syncConfig()
  el('run-target').value = target.id
  renderRun()
}))
el('delete-target').addEventListener('click', handle(async () => {
  if (!editing || !window.confirm('删除目标配置？已生成的报告会保留。')) return
  config = await api('config', 'PUT', { ...config, targets: config.targets.filter(t => t.id !== editing) })
  el('target-form').hidden = true
  syncConfig()
}))
el('settings-form').addEventListener('submit', handle(async () => {
  const settings = JSON.parse(el('settings-json').value)
  config = await api('config', 'PUT', { ...settings, targets: config.targets })
  syncConfig()
  renderRun()
}))

handle(async () => {
  config = await api('config')
  syncConfig()
  await Promise.all([refreshReports(), poll()])
  setInterval(poll, 2000)
})()
