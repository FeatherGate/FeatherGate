import { onBeforeUnmount, type Ref } from 'vue'

// On narrow windows a result is below a long form. Returns a function to call with whether there is a
// new result; it is brought into view once. Until the window is narrow and the kept-alive page is on
// screen, every change of the document, such as opening a page or the menu, tries again.
export function useReveal(panel: Readonly<Ref<HTMLElement | null>>) {
  let pending = false
  let frame = 0
  const observer = new MutationObserver(() => { frame ||= requestAnimationFrame(show) })
  function show() {
    frame = 0
    if (!pending || !panel.value?.isConnected || window.innerWidth > 1040) return
    settle(false)
    panel.value.scrollIntoView({ behavior: 'smooth', block: 'start' })
  }
  function settle(waiting: boolean) {
    pending = waiting
    cancelAnimationFrame(frame)
    frame = 0
    if (waiting) observer.observe(document.body, { childList: true, subtree: true })
    else observer.disconnect()
  }
  onBeforeUnmount(() => settle(false))
  return (result: boolean) => {
    settle(result)
    show()
  }
}
