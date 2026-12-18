import { Notification } from "@/components/api/notification-types"
import ActionCard from "./ActionCard"
import ImportReportCard from "./ImportReportCard"
import LiveImports from "./LiveNotification"
import { LiveImport } from "./placeholderNotifications"

interface NotificationsProps {
    notifications: Notification[] // newest first, as the API sends them
    liveImports: LiveImport[]
}

// reads bottom to top: the newest notification sits at the bottom, with live imports after it
export default function Notifications({ notifications, liveImports }: NotificationsProps) {

    return (
        <div className="mt-auto flex flex-col gap-3 p-3 md:p-5">
            {notifications.length
                ? notifications.toReversed().map(n => n.type === "import_report"
                    ? <ImportReportCard key={n.id} notification={n} />
                    : <ActionCard key={n.id} notification={n} />)
                : <p className="py-10 text-center font-normal text-primary/60">No notifications here.</p>}
            {liveImports.length > 0 && <LiveImports imports={liveImports} />}
        </div>
    )
}
