// handleSummary helper: a short text report on stdout and the full k6 summary plus run metadata as JSON in
// test/load/k6/results/ (spec 12.6: hardware, configuration and dataset are recorded with every result).
function fmt(v) {
  return typeof v === 'number' ? (Math.abs(v) >= 100 ? v.toFixed(0) : v.toFixed(2)) : String(v);
}

export function makeSummary(profile, data, extraMeta) {
  const m = data.metrics;
  const lines = [`\nPayMesh load profile: ${profile}`, ''];
  for (const name of Object.keys(m).sort()) {
    const v = m[name].values;
    if (m[name].type === 'trend') {
      lines.push(`  ${name.padEnd(36)} p50=${fmt(v.med)} p95=${fmt(v['p(95)'])} p99=${fmt(v['p(99)'])} max=${fmt(v.max)}`);
    } else if (m[name].type === 'rate') {
      lines.push(`  ${name.padEnd(36)} ${(v.rate * 100).toFixed(3)}%`);
    } else if (m[name].type === 'counter') {
      lines.push(`  ${name.padEnd(36)} ${fmt(v.count)} (${fmt(v.rate)}/s)`);
    } else if (m[name].type === 'gauge') {
      lines.push(`  ${name.padEnd(36)} ${fmt(v.value)}`);
    }
  }
  const failed = Object.keys(m).filter((k) => m[k].thresholds && Object.values(m[k].thresholds).some((t) => !t.ok));
  lines.push('', failed.length ? `THRESHOLDS FAILED: ${failed.join(', ')}` : 'All thresholds passed.', '');
  const meta = Object.assign(
    {
      profile,
      finished_at: new Date().toISOString(),
      base_url: __ENV.PAYMESH_BASE_URL || 'http://localhost:8080',
      hardware: __ENV.LOAD_HARDWARE || 'unrecorded (set LOAD_HARDWARE, e.g. "4 vCPU / 8 GiB api x2, worker x2, PG16 db.m6i.xlarge")',
      configuration: __ENV.LOAD_CONFIG || 'unrecorded (set LOAD_CONFIG, e.g. "helm values file / commit sha")',
      dataset: __ENV.LOAD_DATASET || 'unrecorded (set LOAD_DATASET, e.g. "fresh database, 1 tenant, 2 sandbox connections")',
    },
    extraMeta || {},
  );
  const stamp = meta.finished_at.replace(/[:.]/g, '-');
  const out = { stdout: lines.join('\n') };
  out[`${__ENV.RESULTS_DIR || 'results'}/${profile}-${stamp}.json`] = JSON.stringify({ meta, summary: data }, null, 2);
  return out;
}
