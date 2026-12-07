export function decimalMicros(value: number) {
  const digits = String(Math.abs(value)).padStart(7, '0');
  return (value < 0 ? '-' : '') + digits.slice(0, -6) + '.' + digits.slice(-6);
}
export function parseMicros(value: string) {
  if (!/^-?\d{1,10}(\.\d{1,6})?$/.test(value)) throw new Error('请输入最多六位小数的金额');
  const [whole, frac = ''] = value.replace(/^-/, '').split('.');
  const n = Number(whole + frac.padEnd(6, '0'));
  if (!Number.isSafeInteger(n) || n > 9e15) throw new Error('金额超出范围');
  return value.startsWith('-') ? -n : n;
}
