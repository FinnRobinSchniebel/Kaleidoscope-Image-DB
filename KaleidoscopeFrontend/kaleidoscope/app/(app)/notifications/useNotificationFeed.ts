import { useCallback, useEffect, useRef, useState } from "react"
import { useInView } from "react-intersection-observer"
import getNotifications_api from "@/components/api/notifications/getNotifications-api"
import { useProtected } from "@/components/api/jwt_apis/ProtectedProvider"
import { Notification } from "@/components/api/notifications/notification-types"
import usePolling from "@/components/KscopeSharedUI/usePolling"
import { Feed, Feeds, fetchNewNotifications, mergeNotifications, updateFeeds } from "./notificationFeed"
import { NotificationFilter } from "./NotificationFilterPanel"

const checkInterval = 30 * 1000
const settleDelay = 50

const noItems: Notification[] = []

// One list per filter, rechecked every 30 seconds and extended while endRef is near
// the view. All's list fills the others, and its checks count for them. onChange
// runs after a first load and whenever a check changed a list; it must be stable.
export default function useNotificationFeed(filter: NotificationFilter, onChange: () => void) {

    const protectedApi = useProtected()
    const [feeds, setFeeds] = useState<Feeds>({})
    const latestFeeds = useRef<Feeds>({}) // what requests read: feeds is stale inside them
    const checkedAt = useRef<Partial<Record<NotificationFilter, number>>>({})
    const loadingMore = useRef(new Set<NotificationFilter>())
    const [loadMoreFailed, setLoadMoreFailed] = useState<NotificationFilter | null>(null)
    const { ref: endRef, inView } = useInView({ rootMargin: "400px" })

    const saveFeed = useCallback((feeds: Feeds, feed: Feed) => {

        latestFeeds.current = updateFeeds(feeds, filter, feed)
        setFeeds(latestFeeds.current)
    }, [filter])

    const markChecked = useCallback(() => {

        const now = Date.now()

        if (filter === "all") checkedAt.current = { all: now, import_report: now, suggested_merge: now, pending_image_update: now }
        else checkedAt.current[filter] = now
    }, [filter])

    const lastCheckedAt = useCallback(
        () => latestFeeds.current[filter] ? checkedAt.current[filter] ?? 0 : 0,
        [filter],
    )

    const fetchPage = useCallback(
        (cursor?: string) => getNotifications_api(protectedApi, { type: filter === "all" ? undefined : filter, cursor }),
        [protectedApi, filter],
    )

    const checkNewest = useCallback(async () => {

        setLoadMoreFailed(null)

        const before = latestFeeds.current[filter]
        const owner = before?.items[0]?.user_id

        if (before && owner) {

            const fetched = await fetchNewNotifications(fetchPage, before.items)

            if (!fetched) return

            if (fetched.length && fetched.every(n => n.user_id === owner)) {

                // loadMore may have extended the list during the fetch
                const feed = latestFeeds.current[filter]

                if (feed?.items[0]?.user_id !== owner) return

                markChecked()

                const items = mergeNotifications(feed.items, fetched)

                if (items === feed.items) return

                saveFeed(latestFeeds.current, { ...feed, items })
                onChange()
                return
            }
        }

        // nothing loaded yet, or the login now belongs to another user
        const page = await fetchPage()

        if (!page || latestFeeds.current[filter] !== before) return

        markChecked()

        if (before && !owner && !page.notifications.length) return

        // another user's login makes every list wrong, not just this one
        saveFeed(owner ? {} : latestFeeds.current, { items: page.notifications, nextCursor: page.next_cursor })
        onChange()
    }, [fetchPage, filter, markChecked, onChange, saveFeed])

    const loadMore = useCallback(async () => {

        const cursor = latestFeeds.current[filter]?.nextCursor

        if (!cursor || loadingMore.current.has(filter)) return

        loadingMore.current.add(filter)

        const page = await fetchPage(cursor).finally(() => loadingMore.current.delete(filter))
        const feed = latestFeeds.current[filter]

        // the list may have been replaced during the fetch
        if (!page || feed?.nextCursor !== cursor) {
            setLoadMoreFailed(filter)
            return
        }

        saveFeed(latestFeeds.current, { items: mergeNotifications(feed.items, page.notifications), nextCursor: page.next_cursor })
    }, [fetchPage, filter, saveFeed])

    usePolling(checkNewest, checkInterval, lastCheckedAt)

    const feed = feeds[filter]
    const nextCursor = feed?.nextCursor

    useEffect(() => {

        // a failed load waits for the next check, which clears the flag
        if (!inView || !nextCursor || loadMoreFailed === filter) return

        // inView lags behind the cards just added; without the wait an extra page loads
        const timer = setTimeout(loadMore, settleDelay)

        return () => clearTimeout(timer)
    }, [inView, nextCursor, loadMoreFailed, filter, loadMore])

    // a list filled from All can be empty while older pages still hold items
    const loaded = feed !== undefined && (feed.items.length > 0 || !nextCursor)

    return { notifications: feed?.items ?? noItems, loaded, endRef }
}
