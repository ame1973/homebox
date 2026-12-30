import type { MediaOwner } from '@/lib/api/media-writes'
import { quoteExactText } from '@/lib/text-literal'

// Derive the label from the snapshot being reviewed, not a previous lookup.
export function captureOwnerLabel(owner: MediaOwner): string {
  if (owner.kind === 'unit') return quoteExactText(owner.value.asset_code)
  if (owner.kind === 'location') return `${quoteExactText(owner.value.name)} (${quoteExactText(owner.value.code)})`
  return quoteExactText(owner.value.name)
}
