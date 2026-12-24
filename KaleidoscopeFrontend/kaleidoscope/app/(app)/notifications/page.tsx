'use client'

import { useState } from "react"
import { useProtected } from "@/components/api/jwt_apis/ProtectedProvider"
import useNotificationCounts from "@/components/KscopeSharedUI/notifications/useNotificationCounts"
import NotificationFilterPanel, { NotificationFilter } from "./NotificationFilterPanel"
import Notifications from "./Notifications"
import { placeholderLiveImports, placeholderNotifications } from "./placeholderNotifications"

export default function NotificationsPage() {

    const [filter, setFilter] = useState<NotificationFilter>("all")
    const counts = useNotificationCounts(useProtected())
    const visible = placeholderNotifications.filter(n => filter === "all" || n.type === filter)
    const showLive = filter === "all" || filter === "import_report"

    const selectFilter = (next: NotificationFilter) => {

        setFilter(next)
        window.scrollTo({ top: 0, behavior: "instant" })
    }

    // --filter-h is the filter bar's height; the live dock sticks below it
    return (
        <div className="flex flex-1 flex-col pb-(--nav-h) [--filter-h:50px] md:[--filter-h:54px]">
            <NotificationFilterPanel active={filter} counts={counts} onSelect={selectFilter} />
            <Notifications notifications={visible} liveImports={showLive ? placeholderLiveImports : []} />
        </div>
    )
}
