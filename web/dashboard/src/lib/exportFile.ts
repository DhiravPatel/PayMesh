import { exportsApi } from '../api/endpoints';
import type { DataExport } from '../api/types';

/** Saves a completed export's file (signed-in download, then a local link). */
export async function downloadExport(exp: Pick<DataExport, 'id' | 'format'>): Promise<void> {
  const res = await exportsApi.download(exp.id);
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = `paymesh-export-${exp.id}.${exp.format === 'jsonl' || exp.format === 'json' ? exp.format : 'csv'}`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 10_000);
}
