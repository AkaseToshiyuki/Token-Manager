export function decimalMicros(value: number) {
  const digits = String(Math.abs(value)).padStart(7, '0');
  return (value < 0 ? '-' : '') + digits.slice(0, -6) + '.' + digits.slice(-6);
}
// 费率单位：纳单位/token（1e-9 元）。界面输入「元/百万 Token」，1 元/M = 1000 纳单位；
// 后端上限 rate ≤ 1e12（= 10 亿元/百万 Token）。
export const NANO_RATE_LIMIT = 1_000_000_000_000;

/** 「元/百万 Token」十进制文本（最多 3 位小数）→ 整数纳单位；非法或超限返回 null。 */
export function parseNanoRate(value: string): number | null {
  if (!/^\d{1,9}(\.\d{1,3})?$/.test(value)) return null;
  const [whole, frac = ''] = value.split('.');
  const nano = Number(whole + frac.padEnd(3, '0'));
  return Number.isSafeInteger(nano) && nano <= NANO_RATE_LIMIT ? nano : null;
}

/** 整数纳单位 → 「元/百万 Token」显示文本（去除多余的尾随 0）。 */
export function formatNanoRate(nano: number): string {
  const digits = String(nano).padStart(4, '0');
  const text = `${digits.slice(0, -3)}.${digits.slice(-3)}`;
  return text.replace(/(\.\d*?)0+$/, '$1').replace(/\.$/, '');
}

export function parseMicros(value: string) {
  if (!/^-?\d{1,10}(\.\d{1,6})?$/.test(value)) throw new Error('请输入最多六位小数的金额');
  const [whole, frac = ''] = value.replace(/^-/, '').split('.');
  const n = Number(whole + frac.padEnd(6, '0'));
  if (!Number.isSafeInteger(n) || n > 9e15) throw new Error('金额超出范围');
  return value.startsWith('-') ? -n : n;
}
