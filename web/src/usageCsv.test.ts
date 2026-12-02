import { describe, expect, it } from 'vitest';
import type { UsageMetrics, UsageReport } from './adminApi';
import { usageCSV } from './usageCsv';

const metrics: UsageMetrics = {
  requests: 5,
  succeeded: 3,
  failed: 1,
  canceled: 0,
  metered_requests: 2,
  input_tokens: 12000,
  output_tokens: 345,
  total_tokens: 12345,
  exact_tokens: 12345,
  estimated_tokens: 0,
  average_queue_us: null,
  average_ttft_us: 0,
  average_output_tps_milli: 24567,
};

function sample(): UsageReport {
  return {
    generated_at: 10000,
    from: 100,
    to: 9999,
    bucket: 'hour',
    bucket_ms: 3600000,
    filters: { api_key_id: 'key-1', logical_model_id: 'model-1', backend_id: 'backend-1' },
    summary: metrics,
    series: [{ ...metrics, start_at: 0 }],
    by_api_key: [{ ...metrics, id: 'key-1', name: '团队, "A"' }],
    by_logical_model: [{ ...metrics, id: 'model-1', name: 'model' }],
    by_backend: [{ ...metrics, requests: 7, id: 'backend-1', name: 'backend' }],
  };
}

function read(blob: Blob): Promise<Uint8Array> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(new Uint8Array(reader.result as ArrayBuffer));
    reader.onerror = () => reject(reader.error);
    reader.readAsArrayBuffer(blob);
  });
}

describe('bounded Owner usage CSV', () => {
  it('exports exact aggregates and filters with stable units; no arbitrary object fields, BOM and distinct empty averages', async () => {
    const report = sample();
    Object.assign(report.summary, { private_field: 'private-fixture' });
    Object.assign(report.by_api_key[0], { prefix: 'private-fixture' });
    const bytes = await read(usageCSV(report));
    expect([...bytes.slice(0, 3)]).toEqual([239, 187, 191]);
    const lines = new TextDecoder().decode(bytes).split('\r\n');
    const prefix = '10000,100,9999,hour,"key-1","model-1","backend-1"';
    const values = '5,3,1,0,2,12000,345,12345,12345,0,,0,24567';
    expect(lines).toEqual([
      'generated_at_ms,from_ms,to_ms,bucket,filter_api_key_id,filter_logical_model_id,filter_backend_id,section,count_unit,bucket_start_ms,dimension_id,dimension_name,requests,succeeded,failed,canceled,metered_requests,input_tokens,output_tokens,total_tokens,exact_tokens,estimated_tokens,average_queue_us,average_ttft_us,average_output_tps_milli',
      prefix + ',summary,logical_request,,"","",' + values,
      prefix + ',time_bucket,logical_request,0,"","",' + values,
      prefix + ',api_key,logical_request,,"key-1","团队, ""A""",' + values,
      prefix + ',logical_model,logical_request,,"model-1","model",' + values,
      prefix + ',backend,attempt,,"backend-1","backend",7,3,1,0,2,12000,345,12345,12345,0,,0,24567',
      '',
    ]);
  });

  it.each([
    '=1+1',
    ' +1',
    '-1',
    '\u0001@x',
    '\u200B＝1',
    '﹢123',
    '＠name',
    '\ttext',
    '\r\ntext',
    '\ufeff\ttext',
  ])('treats untrusted text as a spreadsheet literal (%#)', async (value) => {
    const report = sample();
    report.by_api_key[0].name = value;
    report.by_api_key[0].id = value;
    report.filters.api_key_id = value;
    const text = new TextDecoder().decode(await read(usageCSV(report)));
    expect(text.split('"\'' + value + '"')).toHaveLength(8); // 5 filter occurrences + ID + name
  });

  it('enforces exact row/field limits and UTF-8 byte budget without a partial file', () => {
    const report = sample();
    const item = report.by_api_key[0];
    report.by_api_key = Array(4996).fill(item);
    expect(usageCSV(report).size).toBeGreaterThan(0);
    report.by_api_key.push(item);
    expect(() => usageCSV(report)).toThrow(RangeError);
    report.by_api_key = [{ ...item, name: 'a'.repeat(4097) }];
    expect(() => usageCSV(report)).toThrow(RangeError);
    report.by_api_key = Array(360).fill({ ...item, name: '讯'.repeat(4096) });
    expect(() => usageCSV(report)).toThrow(RangeError);
  });
});
