'use client'

import { useState } from "react"
import useNotificationCounts from "@/components/KscopeSharedUI/notifications/useNotificationCounts"
import { NotificationFilter } from "./notificationFeed"
import NotificationFilterPanel from "./NotificationFilterPanel"
import Notifications from "./Notifications"
import useNotificationFeed, { checkInterval } from "./useNotificationFeed"

export default function NotificationsPage() {

    const [filter, setFilter] = useState<NotificationFilter>("all")
    const { counts, refreshCounts } = useNotificationCounts(checkInterval)
    const { notifications, loaded, endRef } = useNotificationFeed(filter, refreshCounts)

    const selectFilter = (next: NotificationFilter) => {

        setFilter(next)
        window.scrollTo({ top: 0, behavior: "instant" })
    }

    // --filter-h is the filter bar's height; the live dock sticks below it
    return (
        <div className="flex flex-1 flex-col pb-(--nav-h) [--filter-h:50px] md:[--filter-h:54px]">
            <NotificationFilterPanel active={filter} counts={counts} onSelect={selectFilter} />
            {/* no live imports until this screen polls their API */}
            <Notifications notifications={notifications} liveImports={[]} loaded={loaded} endRef={endRef} />
        </div>
    )
}
