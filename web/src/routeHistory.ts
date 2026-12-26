// Native hash navigation creates new entries without state. Stamp each entry so an
// interrupted Back or Forward can be undone without changing either entry's URL.
export function routeHistoryIndex(fallback: number): number {
  const saved = history.state?.vynelRouteIndex
  if (Number.isInteger(saved)) return saved
  const navigation = (window as Window & { navigation?: { currentEntry?: { index: number } } }).navigation
  const index = navigation?.currentEntry?.index ?? fallback
  history.replaceState({ ...history.state, vynelRouteIndex: index }, '')
  return index
}
