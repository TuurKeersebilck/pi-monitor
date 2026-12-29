// Shared formatting/math helpers used by SystemStats and DockerList.

// null means the server couldn't measure it, which is something else than 0

export function fmtPct(v) {
  return v == null ? '-' : v.toFixed(1) + '%'
}

export function fmtBytes(bytesPerSec) {
  if (bytesPerSec === null) return '-'
  if (!bytesPerSec || bytesPerSec <= 0) return '0 B/s'
  if (bytesPerSec >= 1_048_576) return (bytesPerSec / 1_048_576).toFixed(1) + ' MB/s'
  if (bytesPerSec >= 1024) return (bytesPerSec / 1024).toFixed(0) + ' KB/s'
  return Math.round(bytesPerSec) + ' B/s'
}

// Same thresholds as fmtBytes but without the "/s" suffix, for chart axis
// ticks that show a plain byte count rather than a rate.
export function fmtBytesUnit(bytes) {
  if (!bytes || bytes <= 0) return '0 B'
  if (bytes >= 1_048_576) return (bytes / 1_048_576).toFixed(1) + ' MB'
  if (bytes >= 1024) return (bytes / 1024).toFixed(0) + ' KB'
  return Math.round(bytes) + ' B'
}

export function fmtMem(mb) {
  if (mb == null) return '-'
  if (mb >= 1024) return (mb / 1024).toFixed(1) + ' GB'
  return Math.round(mb) + ' MB'
}

export function fmtDuration(seconds) {
  if (seconds < 60) return `${seconds}s`
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ${seconds % 60}s`
  return `${Math.floor(seconds / 3600)}h ${Math.floor(seconds % 3600 / 60)}m`
}

export function avg(numbers) {
  if (!numbers?.length) return 0
  return numbers.reduce((a, b) => a + b, 0) / numbers.length
}

// Averages a long series down to at most max points: a chart isn't wider than that,
// and redrawing thousands of points every second is slow.
export function thin(values, max = 300) {
  const size = Math.ceil(values.length / max)
  if (size <= 1) return values
  const out = []
  for (let i = 0; i < values.length; i += size) out.push(avg(values.slice(i, i + size)))
  return out
}
