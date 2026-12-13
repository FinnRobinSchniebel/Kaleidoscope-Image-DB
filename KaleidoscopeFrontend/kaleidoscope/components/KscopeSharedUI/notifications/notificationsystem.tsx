'use client'

import { ReactNode, useEffect, useState } from "react";
import NotificationIcon, { NotificationDotKind } from "./notificationsIcon";
import { useProtected } from "@/components/api/jwt_apis/ProtectedProvider";
import getNotificationCounts_api, { NotificationCounts } from "@/components/api/getNotificationCounts-api";

interface props {
    children?: ReactNode
    className?: string
}

function dotForCounts(counts: NotificationCounts | null): NotificationDotKind | undefined {

    if (!counts) return undefined

    if (counts.action_needed > 0) return "action"

    const unread = Object.values(counts.unread).reduce((sum, n) => sum + n, 0)
    return unread > 0 ? "info" : undefined
}

export default function NotificationSystem({ children, className }: props) {

    const protectedApi = useProtected()
    const [counts, setCounts] = useState<NotificationCounts | null>(null)

    useEffect(() => {

        let cancelled = false
        getNotificationCounts_api(protectedApi).then(result => {
            if (!cancelled) setCounts(result)
        })

        return () => { cancelled = true }
    }, [protectedApi])

    return (
        <div className='grid grid-cols-1 min-h-dvh w-full'>
            <div className='sticky [grid-area:1/1] top-3 md:top-5 z-10 self-start justify-self-end m-3 md:m-5'>
                <NotificationIcon dot={true} />
            </div>
            <div className={`[grid-area:1/1] ${className ?? ""}`}>
                {children}
            </div>
        </div>
    )
}
