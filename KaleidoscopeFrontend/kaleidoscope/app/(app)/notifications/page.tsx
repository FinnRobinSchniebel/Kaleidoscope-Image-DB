'use client'

import { useEffect, useState } from "react"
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

    useEffect(() => {

        window.scrollTo({ top: document.documentElement.scrollHeight, behavior: "instant" })
    }, [filter])

    return (
        <div className="flex flex-1 flex-col pb-(--nav-h)">
            <NotificationFilterPanel active={filter} counts={counts} onSelect={setFilter} />
            <Notifications notifications={visible} liveImports={showLive ? placeholderLiveImports : []} />
        </div>
    )
}
