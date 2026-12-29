<script>
  import { onDestroy } from 'svelte'
  import { Chart, LineController, LineElement, PointElement, LinearScale, CategoryScale, Filler, Tooltip } from 'chart.js'
  import { fmtBytes, fmtDuration, fmtMem, fmtPct, avg } from './format.js'
  import { isDark, tooltipTheme, chartGridColor, makeGradient, tokenHex } from './chartTheme.js'
  Chart.register(LineController, LineElement, PointElement, LinearScale, CategoryScale, Filler, Tooltip)

  let { containers = [], containerHistory = {}, colors } = $props()

  let expanded = $state(null)
  let sparkCpuCanvas = $state(null)
  let sparkRamCanvas = $state(null)

  // Both sparklines (CPU/RAM) are built and refreshed identically except
  // for which canvas/field/color they use -- looped over instead of
  // duplicating the create/update logic per metric.
  const SPARK_METRICS = [
    { get canvas() { return sparkCpuCanvas }, key: 'cpu_percent', label: 'CPU %', get color() { return tokenHex('accent', '#007aff') }, chart: null },
    { get canvas() { return sparkRamCanvas }, key: 'mem_percent', label: 'RAM %', get color() { return tokenHex('green', '#34c759') }, chart: null },
  ]

  function toggle(name) {
    expanded = expanded === name ? null : name
  }

  function shortImage(image) {
    const parts = image.split('/')
    return parts[parts.length - 1]
  }

  function clamp(v) {
    return Math.min(Math.max(v || 0, 0), 100)
  }

  function barColor(pct) {
    if (pct >= 90) return 'var(--red)'
    if (pct >= 75) return 'var(--orange)'
    return null
  }

  // Sort: running first, then preserve arrival order
  let grouped = $derived.by(() => {
    const map = {}
    for (const c of containers) {
      const g = c.group || 'Containers'
      if (!map[g]) map[g] = []
      map[g].push(c)
    }
    for (const g of Object.keys(map)) {
      map[g].sort((a, b) => {
        if (a.running !== b.running) return a.running ? -1 : 1
        return 0
      })
    }
    return Object.entries(map).sort(([a], [b]) => a.localeCompare(b))
  })

  function makeSparkChart(canvas, label, borderColor, data) {
    const dark = isDark()
    const ctx = canvas.getContext('2d')
    const grad = makeGradient(ctx, borderColor, 64, 0.22)
    return new Chart(canvas, {
      type: 'line',
      data: {
        labels: data.map((_, i) => i),
        datasets: [{
          label,
          data,
          borderColor,
          backgroundColor: grad,
          fill: true,
          tension: 0.4,
          borderWidth: 1.5,
          pointRadius: 0,
          pointHoverRadius: 3,
        }]
      },
      options: {
        responsive: true,
        maintainAspectRatio: false,
        animation: false,
        plugins: {
          legend: { display: false },
          tooltip: {
            callbacks: { label: c => `${label}: ${c.parsed.y.toFixed(1)}%` },
            ...tooltipTheme(dark),
            borderWidth: 1,
            padding: 6,
            cornerRadius: 6,
          }
        },
        scales: {
          x: { display: false },
          y: {
            min: 0,
            max: 100,
            border: { display: false },
            grid: { color: chartGridColor(dark) },
            ticks: {
              callback: v => v + '%',
              maxTicksLimit: 3,
              font: { size: 10 },
              color: dark ? 'rgba(240,240,245,0.4)' : 'rgba(28,28,30,0.4)',
              padding: 4,
            }
          }
        }
      }
    })
  }

  function destroyCharts() {
    for (const m of SPARK_METRICS) {
      m.chart?.destroy()
      m.chart = null
    }
  }

  let chartsReady = $state(false)

  // Create/recreate both charts when their canvases or the colors change. The canvases
  // also change when a container is recreated while its row is open.
  $effect(() => {
    colors
    chartsReady = false
    if (SPARK_METRICS.some(m => !m.canvas)) { destroyCharts(); return }
    const frame = requestAnimationFrame(() => {
      destroyCharts()
      for (const m of SPARK_METRICS) m.chart = makeSparkChart(m.canvas, m.label, m.color, [])
      chartsReady = true
    })
    return () => cancelAnimationFrame(frame)
  })

  // Fill both charts once they're ready and again on every new measurement
  $effect(() => {
    if (!chartsReady) return
    const hist = containerHistory[expanded] ?? []
    for (const m of SPARK_METRICS) {
      m.chart.data.labels = hist.map((_, i) => i)
      m.chart.data.datasets[0].data = hist.map(d => d[m.key])
      m.chart.update('none')
    }
  })

  // Average of what was measured, null when there is nothing yet
  function avgOf(hist, key) {
    const values = hist.map(d => d[key]).filter(v => v != null)
    return values.length ? avg(values) : null
  }

  onDestroy(destroyCharts)
</script>

<div class="docker-list">
  {#each grouped as [group, items]}
    {#if grouped.length > 1}
      <div class="group-header">
        <span class="group-name">{group}</span>
        <span class="group-count">{items.length}</span>
      </div>
    {/if}

    {#each items as c (c.name)}
      <div
        class="container-row card-surface"
        class:stopped={!c.running}
        class:is-expanded={expanded === c.name}
        onclick={() => c.running && toggle(c.name)}
        role={c.running ? 'button' : undefined}
        tabindex={c.running ? 0 : undefined}
        aria-expanded={c.running ? expanded === c.name : undefined}
        onkeydown={(e) => {
          if (!c.running || (e.key !== 'Enter' && e.key !== ' ')) return
          e.preventDefault() // the space bar would scroll the page
          toggle(c.name)
        }}
      >
        <!-- Main row -->
        <div class="row-main">
          <span class="status-dot" class:running={c.running}></span>

          <div class="name-cell">
            <span class="container-name" title={c.name}>{c.name}</span>
            {#if c.url}
              <a
                class="container-link"
                href={c.url}
                target="_blank"
                rel="noopener noreferrer"
                title="Open {c.name}"
                aria-label="Open {c.name}"
                onclick={(e) => e.stopPropagation()}
                onkeydown={(e) => e.stopPropagation()}
              >
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" width="13" height="13">
                  <path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>
                  <polyline points="15 3 21 3 21 9"/><line x1="10" y1="14" x2="21" y2="3"/>
                </svg>
              </a>
            {/if}
          </div>
          <span class="image-tag" title={c.image}>{shortImage(c.image)}</span>

          {#if c.running}
            <div class="bars">
              <!-- CPU -->
              <div class="bar-item">
                <span class="bar-label">CPU</span>
                <div class="bar-track">
                  <div
                    class="bar-fill"
                    style="width:{clamp(c.cpu_percent)}%;background:{barColor(c.cpu_percent) ?? 'var(--accent)'}"
                  ></div>
                </div>
                <span class="bar-val">{fmtPct(c.cpu_percent)}</span>
              </div>
              <!-- RAM: shows % + amount used -->
              <div class="bar-item">
                <span class="bar-label">RAM</span>
                <div class="bar-track">
                  <div
                    class="bar-fill"
                    style="width:{clamp(c.mem_percent)}%;background:{barColor(c.mem_percent) ?? 'var(--green)'}"
                  ></div>
                </div>
                <div class="bar-stat">
                  <span class="bar-val">{fmtPct(c.mem_percent)}</span>
                  <span class="bar-sub">{fmtMem(c.mem_used_mb)}</span>
                </div>
              </div>
            </div>

            <div class="net-info">
              <span class="net-tx">↑ {fmtBytes(c.net_tx_bytes_s)}</span>
              <span class="net-rx">↓ {fmtBytes(c.net_rx_bytes_s)}</span>
            </div>
          {/if}

          <span class="uptime-text" title={c.uptime}>{c.uptime}</span>
          <span class="chevron" class:open={expanded === c.name}>{c.running ? '›' : ''}</span>
        </div>

        <!-- Expanded: avg stats + CPU and RAM sparklines side by side -->
        {#if expanded === c.name}
          {@const hist = containerHistory[c.name] ?? []}
          <div class="expanded-section">
            <div class="expand-avgs">
              <div class="avg-item">
                <span class="avg-label">avg CPU</span>
                <span class="avg-val" style="color:var(--accent)">{fmtPct(avgOf(hist, 'cpu_percent'))}</span>
              </div>
              <div class="avg-divider"></div>
              <div class="avg-item">
                <span class="avg-label">avg RAM</span>
                <span class="avg-val" style="color:var(--green)">{fmtPct(avgOf(hist, 'mem_percent'))}</span>
                <span class="avg-sub">{fmtMem(avgOf(hist, 'mem_used_mb'))}</span>
              </div>
              <span class="expand-pts">last {fmtDuration(hist.length ? hist.at(-1).ts - hist[0].ts : 0)}</span>
            </div>
            <div class="spark-row">
              <div class="spark-item">
                <span class="spark-label" style="color:var(--accent)">CPU %</span>
                <div class="spark-wrap">
                  <canvas bind:this={sparkCpuCanvas}></canvas>
                </div>
              </div>
              <div class="spark-item">
                <span class="spark-label" style="color:var(--green)">RAM %</span>
                <div class="spark-wrap">
                  <canvas bind:this={sparkRamCanvas}></canvas>
                </div>
              </div>
            </div>
          </div>
        {/if}
      </div>
    {/each}
  {/each}
</div>

<style>
  .docker-list {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
  }

  .group-header {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    margin-top: 1rem;
    margin-bottom: 0.3rem;
  }

  .group-header:first-child { margin-top: 0; }

  .group-name {
    font-size: 0.68rem;
    font-weight: 700;
    letter-spacing: 0.07em;
    text-transform: uppercase;
    color: var(--text-3);
  }

  .group-count {
    font-size: 0.62rem;
    font-weight: 700;
    padding: 0.1rem 0.4rem;
    border-radius: 999px;
    background: var(--pill);
    color: var(--text-2);
  }

  .container-row {
    border-radius: 12px;
    padding: 0.65rem 1rem;
    cursor: default;
  }

  .container-row[role="button"] { cursor: pointer; }
  .container-row.stopped { opacity: 0.55; }

  /* Main row */
  .row-main {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    min-height: 28px;
  }

  .status-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: var(--red);
    flex-shrink: 0;
  }

  .status-dot.running { background: var(--green); }

  /* Fixed widths, so the columns line up between rows */
  .name-cell {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    width: 200px;
    flex-shrink: 0;
  }

  .container-name {
    font-size: 0.85rem;
    font-weight: 600;
    color: var(--text);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .container-link {
    display: flex;
    flex-shrink: 0;
    color: var(--text-3);
    transition: color 0.15s;
  }

  .container-link:hover { color: var(--accent); }

  .image-tag {
    font-size: 0.72rem;
    color: var(--text-3);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    width: 150px;
    flex-shrink: 0;
  }

  /* Resource bars */
  .bars {
    display: flex;
    gap: 1.25rem;
    flex: 1;
    min-width: 0;
  }

  .bar-item {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    flex: 1 1 0;
    min-width: 0;
    max-width: 220px;
  }

  .bar-label {
    font-size: 0.68rem;
    font-weight: 700;
    color: var(--text-3);
    text-transform: uppercase;
    letter-spacing: 0.03em;
    width: 30px;
    flex-shrink: 0;
  }

  .bar-track {
    flex: 1;
    height: 5px;
    background: var(--ring-track);
    border-radius: 999px;
    overflow: hidden;
  }

  .bar-fill {
    height: 100%;
    border-radius: 999px;
    transition: width 0.6s cubic-bezier(0.34, 1.2, 0.64, 1);
  }

  .bar-val {
    font-size: 0.72rem;
    font-weight: 600;
    color: var(--text-2);
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    min-width: 44px;
    text-align: right;
  }

  /* RAM stat: % stacked above amount */
  .bar-stat {
    display: flex;
    flex-direction: column;
    align-items: flex-end;
    gap: 1px;
    min-width: 48px;
  }

  .bar-sub {
    font-size: 0.62rem;
    color: var(--text-3);
    font-variant-numeric: tabular-nums;
    line-height: 1;
  }

  /* Network */
  .net-info {
    display: flex;
    flex-direction: column;
    gap: 0.1rem;
    width: 80px;
    flex-shrink: 0;
  }

  .net-tx, .net-rx {
    font-size: 0.7rem;
    font-weight: 600;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }

  .net-tx { color: var(--green); }
  .net-rx { color: var(--accent); }

  .uptime-text {
    font-size: 0.7rem;
    color: var(--text-3);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    text-align: right;
    width: 125px;
    flex-shrink: 0;
    margin-left: auto;
  }

  .chevron {
    font-size: 1.1rem;
    color: var(--text-3);
    width: 8px;
    text-align: center;
    flex-shrink: 0;
    transition: transform 0.2s ease;
    line-height: 1;
  }

  .chevron.open { transform: rotate(90deg); }

  /* Expanded section */
  .expanded-section {
    margin-top: 0.75rem;
    padding-top: 0.75rem;
    border-top: 1px solid var(--border-subtle);
    display: flex;
    flex-direction: column;
    gap: 0.65rem;
  }

  /* Avg stats row */
  .expand-avgs {
    display: flex;
    align-items: center;
    gap: 0.75rem;
  }

  .avg-item {
    display: flex;
    align-items: baseline;
    gap: 0.3rem;
  }

  .avg-label {
    font-size: 0.68rem;
    font-weight: 700;
    color: var(--text-3);
    text-transform: uppercase;
    letter-spacing: 0.04em;
  }

  .avg-val {
    font-size: 0.82rem;
    font-weight: 700;
    letter-spacing: -0.02em;
    font-variant-numeric: tabular-nums;
  }

  .avg-sub {
    font-size: 0.68rem;
    color: var(--text-3);
    font-variant-numeric: tabular-nums;
  }

  .avg-divider {
    width: 1px;
    height: 14px;
    background: var(--border-subtle);
    flex-shrink: 0;
  }

  .expand-pts {
    font-size: 0.65rem;
    color: var(--text-3);
    margin-left: auto;
  }

  /* Two sparklines side by side */
  .spark-row {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 0.75rem;
  }

  .spark-item {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .spark-label {
    font-size: 0.68rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
  }

  .spark-wrap {
    height: 64px;
    position: relative;
  }

  .spark-wrap canvas {
    width: 100% !important;
    height: 100% !important;
  }

  /* Responsive */
  @media (max-width: 1000px) {
    .image-tag { display: none; }
  }

  /* Two lines per container: name and uptime, with the bars below */
  @media (max-width: 768px) {
    .row-main { flex-wrap: wrap; row-gap: 0.4rem; }
    .name-cell { flex: 1 1 0; width: auto; min-width: 0; }
    .uptime-text { width: auto; }
    .bars { order: 1; flex-basis: 100%; padding-left: calc(7px + 0.75rem); }
    .bar-item { max-width: none; }
    .net-info { display: none; }
  }

  @media (max-width: 480px) {
    .spark-row { grid-template-columns: 1fr; }
  }
</style>
