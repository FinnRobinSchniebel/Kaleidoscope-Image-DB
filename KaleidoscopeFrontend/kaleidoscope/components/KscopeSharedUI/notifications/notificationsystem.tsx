'use client'

import { ReactNode, Suspense } from "react";
import NotificationIcon, { NotificationDotKind } from "./notificationsIcon";
import useNotificationCounts from "./useNotificationCounts";
import { useProtected } from "@/components/api/jwt_apis/ProtectedProvider";
import { NotificationCounts, needsAction, unreadTotal } from "@/components/api/getNotificationCounts-api";

interface props {
    children?: ReactNode
    className?: string
}

function dotForCounts(counts: NotificationCounts | null): NotificationDotKind | undefined {

    // return "info"

    if (!counts) return undefined

    if (needsAction(counts)) return "action"

    return unreadTotal(counts) > 0 ? "info" : undefined
}

export default function NotificationSystem({ children, className }: props) {

    const counts = useNotificationCounts(useProtected())

    return (
        <div className='grid grid-cols-1 min-h-dvh w-full'>
            <div className='sticky [grid-area:1/1] top-3 md:top-5 z-10 self-start justify-self-end m-3 md:m-5'>
                <Suspense fallback={null}>
                    <NotificationIcon dot={dotForCounts(counts)} count={unreadTotal(counts)} />
                </Suspense>
            </div>
            <div className={`[grid-area:1/1] ${className ?? ""}`}>
                {children}
            </div>
        </div>
    )
}
