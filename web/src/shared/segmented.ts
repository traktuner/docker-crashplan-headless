/**
 * Whether a segmented control turns into a menu on narrow screens.
 *
 * Short labels still fit a phone; longer sets of four or more do not. Tab bars
 * never collapse: a menu hides the other tabs, so on phones they wrap instead.
 */
export function collapsesToMenu(options: readonly { label: string }[], tabs: boolean): boolean {
  if (tabs) return false
  return options.length >= 4 && options.reduce((n, o) => n + o.label.length, 0) > 24
}
