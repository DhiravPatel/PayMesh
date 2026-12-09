import { useEffect } from 'react';

let unsaved = false;

/** Asks before unsaved changes are lost. True when the person may go. */
export const confirmLeave = () => !unsaved || window.confirm('Leave without saving your changes?');

/** While `dirty`, asks before the page is left: by closing the tab, by a link, or by changing account or mode. */
export function useLeaveWarning(dirty: boolean): void {
  useEffect(() => {
    if (!dirty) return;
    unsaved = true;
    const onUnload = (e: BeforeUnloadEvent) => e.preventDefault();
    const onClick = (e: MouseEvent) => {
      const a = e.target instanceof Element ? e.target.closest<HTMLAnchorElement>('a[href]') : null;
      if (!a || a.target || a.pathname === window.location.pathname || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return;
      if (confirmLeave()) return;
      e.preventDefault();
      e.stopPropagation();
    };
    window.addEventListener('beforeunload', onUnload);
    document.addEventListener('click', onClick, true);
    return () => {
      unsaved = false;
      window.removeEventListener('beforeunload', onUnload);
      document.removeEventListener('click', onClick, true);
    };
  }, [dirty]);
}
