import { cn } from "@/lib/utils"
import { Notification, NotificationStatus, Outcome } from "@/components/api/notification-types"
import ImportReportContent from "./ImportReportContent"
import LiveImports from "./LiveNotification"
import NotificationCard, { NotificationCardProps } from "./NotificationCard"
import { LiveImport } from "./placeholderNotifications"
import { BellTone } from "./StatusBell"

const outcomeClass: Record<Outcome, string> = {
    completed: "text-primary/70",
    failed: "text-red-700 font-semibold",
    cancelled: "text-primary/50",
}

const statusLooks: Record<NotificationStatus, { tone: BellTone, pill: string }> = {
    pending: { tone: "action", pill: "bg-amber-400/35 text-amber-950" },
    declined: { tone: "info", pill: "bg-primary/10 text-primary/70" },
    combined: { tone: "info", pill: "bg-emerald-400/30 text-emerald-950" },
    accepted: { tone: "info", pill: "bg-emerald-400/30 text-emerald-950" },
    invalid: { tone: "invalid", pill: "bg-primary/10 text-primary/60" },
}

function describeStatus(status: NotificationStatus): Pick<NotificationCardProps, "tone" | "state" | "disabled"> {

    const { tone, pill } = statusLooks[status]

    return {
        tone,
        state: <span className={cn("rounded-full px-2 py-0.5 text-xs font-medium", pill)}>{status}</span>,
        disabled: status === "invalid",
    }
}

function prepareCard(notification: Notification): NotificationCardProps {

    const shared = { date: notification.created_at, unread: !notification.read_at }

    switch (notification.type) {
        case "import_report": {
            const report = notification.payload

            return {
                ...shared,
                tone: "info",
                title: report.origin,
                sub: report.outcome === "failed" ? report.error : undefined,
                state: <span className={cn("text-sm", outcomeClass[report.outcome])}>{report.outcome}</span>,
                children: <ImportReportContent report={report} />,
            }
        }
        case "suggested_merge": {
            const count = notification.payload.candidates.length

            return {
                ...shared,
                ...describeStatus(notification.status),
                title: "Possible duplicate",
                sub: `${count} candidate ${count === 1 ? "set" : "sets"}`,
            }
        }
        case "pending_image_update": {
            const { service, source_id } = notification.payload

            return {
                ...shared,
                ...describeStatus(notification.status),
                title: "Images changed at the source",
                sub: `${service} ${source_id}`,
            }
        }
    }
}

interface NotificationsProps {
    notifications: Notification[] // newest first, as the API sends them
    liveImports: LiveImport[]
}

// reads bottom to top: the newest notification sits at the bottom, with live imports after it
export default function Notifications({ notifications, liveImports }: NotificationsProps) {

    return (
        <div className="mt-auto flex flex-col gap-2 p-3 md:p-5">
            {notifications.length
                ? notifications.toReversed().map(n => <NotificationCard key={n.id} {...prepareCard(n)} />)
                : <p className="py-10 text-center font-normal text-primary/60">No notifications here.</p>}
            {liveImports.length > 0 && <LiveImports imports={liveImports} />}
        </div>
    )
}
