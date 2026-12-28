import { Link } from 'react-router'
import { Button } from '@/components/ui/button'
import { mutationControl } from '@/components/mutation-review'
import type { Item } from '@/lib/api/catalog'
import { addressableItem, type catalogNavigationState } from '@/lib/catalog-navigation'
import { stockRoute, unitCreateRoute } from '@/lib/holding-navigation'
import { messages } from '@/lib/messages'

export function PlacementLink({ item, navigationState }: { item: Item; navigationState: ReturnType<typeof catalogNavigationState> }) {
  if (item.status !== 'active' || !addressableItem(item.id)) return null
  const individual = item.tracking_mode === 'individual'
  return <Button asChild className={mutationControl}>
    <Link to={individual ? unitCreateRoute(item.id) : stockRoute(item.id, 'receive')} state={navigationState}>
      {individual ? messages.holdings.createUnit : messages.holdings.actions.receive}
    </Link>
  </Button>
}
