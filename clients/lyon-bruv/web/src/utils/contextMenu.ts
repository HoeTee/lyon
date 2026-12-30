export function preserveNativeMenu(target: Element) {
  return !!target.closest('a, input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="textbox"]') ||
    !!window.getSelection()?.toString().trim();
}
