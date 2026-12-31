export function preserveNativeMenu(target: Element) {
  if (target.closest('a, input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="textbox"]')) return true;
  const selection = window.getSelection();
  if (!selection?.toString().trim()) return false;
  for (let i = 0; i < selection.rangeCount; i++) {
    if (selection.getRangeAt(i).intersectsNode(target)) return true;
  }
  return false;
}
