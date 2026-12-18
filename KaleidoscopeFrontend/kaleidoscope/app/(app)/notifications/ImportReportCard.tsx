import { ChevronRight } from "lucide-react"
import { ImportReport, ImportReportNotification, Outcome } from "@/components/api/notification-types"
import ImportSummary, { ImportStats } from "./ImportSummary"
import { NotificationTime } from "./NotificationCard"

function countReportItems(report: ImportReport): ImportStats {

    return {
        added: report.added?.length ?? 0,
        updated: report.updated?.length ?? 0,
        pending: report.pending?.length ?? 0,
        skipped: report.skipped?.length ?? 0,
        failed: report.failed?.length ?? 0,
        missing: report.missing?.length ?? 0,
        unchanged: report.unchanged,
    }
}

const outcomeClass: Record<Outcome, string> = {
    completed: "text-primary/70",
    failed: "text-red-700 font-semibold",
    cancelled: "text-primary/50",
}

export default function ImportReportCard({ notification }: { notification: ImportReportNotification }) {

    const report = notification.payload

    return (
        <ImportSummary
            title={report.origin}
            sub={report.outcome === "failed" ? report.error : undefined}
            state={<span className={`text-sm ${outcomeClass[report.outcome]}`}>{report.outcome}</span>}
            time={<NotificationTime date={notification.created_at} />}
            stats={countReportItems(report)}
            unread={!notification.read_at}
        >
            {/* opens the details popup once that's built */}
            <div className="mt-2 ml-7.5">
                <button className="inline-flex cursor-pointer items-center gap-0.5 text-sm font-medium text-sky-800 underline-offset-2 hover:underline">
                    Details <ChevronRight className="size-4" />
                </button>
            </div>
        </ImportSummary>
    )
}
