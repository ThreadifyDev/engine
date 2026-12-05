import { useEffect, useRef } from 'react';

/**
 * Closes a dialog on Escape while it is open, unless it is busy (saving,
 * deleting). Pair with a backdrop click handler for mouse users.
 */
export function useDialogDismiss(open: boolean, onClose: () => void, busy = false) {
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    if (!open || busy) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.stopPropagation();
        onCloseRef.current();
      }
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [open, busy]);
}
