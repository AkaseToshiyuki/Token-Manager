import { useState } from 'react';

export function useTokenStack() {
  const [visible, change] = useState([true, true, true]);
  function peak(rows: number[][]) {
    return Math.max(
      0,
      ...rows.map((row) => row.reduce((sum, n, i) => sum + (visible[i] ? n : 0), 0)),
    );
  }
  return { visible, change, peak };
}
