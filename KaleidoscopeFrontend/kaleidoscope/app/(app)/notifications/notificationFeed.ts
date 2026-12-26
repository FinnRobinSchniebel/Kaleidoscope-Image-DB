import { Notification, NotificationPage, NotificationType, notificationTypes } from "@/components/api/notifications/notification-types"

export type NotificationFilter = NotificationType | "all"

export interface Feed {
    items: Notification[]
    nextCursor?: string // marks the bottom of items; absent at the end of the list
}

export type Feeds = Partial<Record<NotificationFilter, Feed>>

// All's list and its checks count for every filter; any other counts only for itself.
export function listCoveredFilters(filter: NotificationFilter): NotificationFilter[] {

    return filter === "all" ? ["all", ...notificationTypes] : [filter]
}

function isNewer(fetched: Notification, known: Notification): boolean {

    const updatedLater = Date.parse(fetched.updated_at) - Date.parse(known.updated_at)

    return updatedLater > 0 || (updatedLater === 0 && !known.read_at && !!fetched.read_at)
}

// Newest first, like the API. An older copy never replaces a newer one. Returns
// `current` itself when `fetched` holds nothing new, so setting it doesn't render.
export function mergeNotifications(current: Notification[], fetched: Notification[]): Notification[] {

    const byId = new Map(current.map(n => [n.id, n]))
    let changed = false

    for (const n of fetched) {

        const known = byId.get(n.id)

        if (known && !isNewer(n, known)) continue

        byId.set(n.id, n)
        changed = true
    }

    if (!changed) return current

    return [...byId.values()].sort((a, b) =>
        Date.parse(b.created_at) - Date.parse(a.created_at) || (a.id < b.id ? 1 : -1))
}

// Saves one filter's list and drops any that belong to another user. All's list also
// fills the others: it has no gaps, so its items of a type are the start of that
// type's list. The reverse would leave gaps in All.
export function updateFeeds(feeds: Feeds, filter: NotificationFilter, feed: Feed): Feeds {

    const owner = feed.items[0]?.user_id
    const next: Feeds = {}

    for (const [key, other] of Object.entries(feeds) as [NotificationFilter, Feed][]) {

        const otherOwner = other.items[0]?.user_id

        if (!owner || !otherOwner || owner === otherOwner) next[key] = other
    }

    next[filter] = feed

    for (const covered of listCoveredFilters(filter)) {

        if (covered === filter) continue

        const items = feed.items.filter(n => n.type === covered)
        const known = next[covered]

        // a cursor works for any type; either list at its end completes the merged one
        next[covered] = known
            ? { items: mergeNotifications(known.items, items), nextCursor: feed.nextCursor && known.nextCursor }
            : { items, nextCursor: feed.nextCursor }
    }

    return next
}

// Fetches from the newest page down until a page holds an item of `current` (which
// must not be empty) or another user's. null if any page failed: keeping only the
// first pages would hide the gap below them from the next check.
export async function fetchNewNotifications(
    fetchPage: (cursor?: string) => Promise<NotificationPage | null>,
    current: Notification[],
): Promise<Notification[] | null> {

    const knownIds = new Set(current.map(n => n.id))
    const owner = current[0].user_id
    const fetched: Notification[] = []
    let cursor: string | undefined

    do {
        const page = await fetchPage(cursor)

        if (!page) return null

        fetched.push(...page.notifications)

        if (page.notifications.some(n => knownIds.has(n.id) || n.user_id !== owner)) break

        cursor = page.next_cursor
    } while (cursor)

    return fetched
}
