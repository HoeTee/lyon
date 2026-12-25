import { useEffect, useState } from 'react';

// Keep only the outgoing surface mounted; the store and back stack close immediately.
export function useDialogExit<T>(value: T) {
  const [previous, setPrevious] = useState(value);
  useEffect(() => {
    if (value || window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      setPrevious(value);
      return;
    }
    const timer = setTimeout(() => setPrevious(value), 160);
    return () => clearTimeout(timer);
  }, [value]);
  return value || previous;
}
