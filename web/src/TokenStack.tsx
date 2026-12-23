import { useLayoutEffect, useRef, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
const labels = ['输入命中', '输入未命中', '输出'];
const colors = ['hit', 'miss', 'out'];
export function TokenLegend({
  visible,
  change,
}: {
  visible: boolean[];
  change: (value: boolean[]) => void;
}) {
  return (
    <div className="token-legend" role="group" aria-label="图例">
      {labels.map((label, i) => (
        <button
          type="button"
          key={label}
          aria-pressed={visible[i]}
          onClick={() => {
            const next = visible.map((on, j) => (i === j ? !on : on));
            change(next.some(Boolean) ? next : next.map(() => true));
          }}
        >
          <i className={'stack-' + colors[i]} />
          {label}
        </button>
      ))}
    </div>
  );
}
export function TokenStack({
  values,
  max,
  visible,
}: {
  values: number[];
  max: number;
  visible: boolean[];
}) {
  return (
    <>
      {[2, 1, 0].map((i) =>
        visible[i] && values[i] > 0 && max > 0 ? (
          <i
            key={i}
            className={'stack-' + colors[i]}
            style={{ height: (100 * values[i]) / max + '%' }}
          />
        ) : null,
      )}
    </>
  );
}
export function ChartTooltip({
  anchor,
  children,
  id,
}: {
  anchor: HTMLElement;
  children: ReactNode;
  id: string;
}) {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const box = ref.current!;
    function place() {
      const r = anchor.getBoundingClientRect();
      const top = r.top - box.offsetHeight - 10;
      box.style.left =
        Math.max(
          8,
          Math.min(
            r.left + r.width / 2 - box.offsetWidth / 2,
            window.innerWidth - box.offsetWidth - 8,
          ),
        ) + 'px';
      box.style.top =
        Math.max(
          8,
          top > 8 ? top : Math.min(r.bottom + 10, window.innerHeight - box.offsetHeight - 8),
        ) + 'px';
    }
    place();
    window.addEventListener('scroll', place, true);
    window.addEventListener('resize', place);
    return () => {
      window.removeEventListener('scroll', place, true);
      window.removeEventListener('resize', place);
    };
  }, [anchor, children]);
  return createPortal(
    <div ref={ref} role="tooltip" id={id} className="bill-tip">
      {children}
    </div>,
    document.body,
  );
}
