import { cn } from "@/lib/utils"
import { ActionNotification, NotificationStatus } from "@/components/api/notification-types"
import { BellTone, NotificationHeader, NotificationTime, StatusBell, notificationBoxClass } from "./NotificationCard"

function describeAction(notification: ActionNotification): { title: string, detail: string } {

    if (notification.type === "suggested_merge") {
        const count = notification.payload.candidates.length
        return { title: "Possible duplicate", detail: `${count} candidate ${count === 1 ? "set" : "sets"}` }
    }

    const { service, source_id } = notification.payload
    return { title: "Images changed at the source", detail: `${service} ${source_id}` }
}

const pillClass: Record<NotificationStatus, string> = {
    pending: "bg-amber-400/35 text-amber-950",
    declined: "bg-primary/10 text-primary/70",
    combined: "bg-emerald-400/30 text-emerald-950",
    accepted: "bg-emerald-400/30 text-emerald-950",
    invalid: "bg-primary/10 text-primary/60",
}

// clicking opens nothing until the review interfaces exist
export default function ActionCard({ notification }: { notification: ActionNotification }) {

    const { title, detail } = describeAction(notification)
    const { status } = notification
    const unread = !notification.read_at
    const tone: BellTone = status === "invalid" ? "invalid" : status === "pending" ? "action" : "info"

    const header = (
        <NotificationHeader
            lead={<StatusBell tone={tone} unread={unread} />}
            title={title}
            sub={detail}
            state={<span className={`rounded-full px-2 py-0.5 text-xs font-medium ${pillClass[status]}`}>{status}</span>}
            time={<NotificationTime date={notification.created_at} />}
        />
    )

    if (status === "invalid") {
        return <div className={cn(notificationBoxClass(false), "opacity-60 grayscale")}>{header}</div>
    }

    return (
        <button className={cn(notificationBoxClass(unread), "w-full cursor-pointer transition-colors hover:bg-secondary/30")}>
            {header}
        </button>
    )
}
