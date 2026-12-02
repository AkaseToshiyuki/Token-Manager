import type { UsageMetrics, UsageReport } from './adminApi';

const metricKeys = [
  'requests',
  'succeeded',
  'failed',
  'canceled',
  'metered_requests',
  'input_tokens',
  'output_tokens',
  'total_tokens',
  'exact_tokens',
  'estimated_tokens',
  'average_queue_us',
  'average_ttft_us',
  'average_output_tps_milli',
] as const satisfies ReadonlyArray<keyof UsageMetrics>;

function tooLarge(): never {
  throw new RangeError('用量 CSV 超出本地导出上限，请缩小时间窗口、调整筛选或缩短资源名称。');
}

function csvText(value: string): string {
  if (value.length > 4096) return tooLarge();
  // Normalize only for detection (e.g. full-width ＝), never for display.
  const probe = value.normalize('NFKC');
  const dangerous = /^[\p{Z}\p{C}]*[=+@-]/u.test(probe) || /^[\p{Z}\p{C}]*[\t\r\n]/u.test(probe);
  return '"' + (dangerous ? "'" : '') + value.replace(/"/g, '""') + '"';
}

export function usageCSV(report: UsageReport): Blob {
  const count =
    1 +
    report.series.length +
    report.by_api_key.length +
    report.by_logical_model.length +
    report.by_backend.length;
  if (count > 5000) return tooLarge();
  const header =
    [
      'generated_at_ms',
      'from_ms',
      'to_ms',
      'bucket',
      'filter_api_key_id',
      'filter_logical_model_id',
      'filter_backend_id',
      'section',
      'count_unit',
      'bucket_start_ms',
      'dimension_id',
      'dimension_name',
      ...metricKeys,
    ].join(',') + '\r\n';
  const parts = ['\uFEFF', header];
  const encoder = new TextEncoder();
  let bytes = 3 + header.length;
  const prefix = [
    report.generated_at,
    report.from,
    report.to,
    report.bucket,
    csvText(report.filters.api_key_id ?? ''),
    csvText(report.filters.logical_model_id ?? ''),
    csvText(report.filters.backend_id ?? ''),
  ].join(',');
  function add(
    section: string,
    m: UsageMetrics,
    bucketStart: number | null = null,
    id = '',
    name = '',
  ) {
    const row =
      [
        prefix,
        section,
        section === 'backend' ? 'attempt' : 'logical_request',
        bucketStart,
        csvText(id),
        csvText(name),
        ...metricKeys.map((key) => m[key]),
      ].join(',') + '\r\n';
    bytes += encoder.encode(row).byteLength;
    if (bytes > 4 * 1024 * 1024) return tooLarge();
    parts.push(row);
  }
  add('summary', report.summary);
  for (const item of report.series) add('time_bucket', item, item.start_at);
  for (const [section, dimensions] of [
    ['api_key', report.by_api_key],
    ['logical_model', report.by_logical_model],
    ['backend', report.by_backend],
  ] as const) {
    for (const item of dimensions) add(section, item, null, item.id, item.name);
  }
  return new Blob(parts, { type: 'text/csv;charset=utf-8' });
}

export function downloadUsageCSV(report: UsageReport) {
  const url = URL.createObjectURL(usageCSV(report));
  const link = document.createElement('a');
  link.href = url;
  link.download = `tokenmanager-usage-${report.generated_at}.csv`;
  try {
    document.body.append(link);
    link.click();
  } finally {
    link.remove();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
}
