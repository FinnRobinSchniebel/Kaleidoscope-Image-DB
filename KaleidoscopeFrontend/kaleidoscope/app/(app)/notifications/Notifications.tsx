import { cn } from "@/lib/utils"
import { LiveImport, Notification, NotificationStatus, Outcome } from "@/components/api/notifications/notification-types"
import ImportReportContent from "./ImportReportContent"
import LiveImports from "./LiveNotification"
import NotificationCard, { NotificationCardProps } from "./NotificationCard"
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
    loaded: boolean // false until the list's first page arrives
    endRef: (node: Element | null) => void // watches the end of the list, to load more
}

export default function Notifications({ notifications, liveImports, loaded, endRef }: NotificationsProps) {

    return (
        <div className="flex flex-col gap-2 p-3 md:p-5">
            {liveImports.length > 0 && <LiveImports imports={liveImports} />}
            {notifications.map(n => <NotificationCard key={n.id} {...prepareCard(n)} />)}
            {loaded && !notifications.length && <p className="py-10 text-center font-normal text-primary/60">No notifications here.</p>}
            <div ref={endRef} aria-hidden />
        </div>
    )
}
