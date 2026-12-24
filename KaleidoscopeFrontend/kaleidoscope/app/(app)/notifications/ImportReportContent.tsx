import { ChevronRight } from "lucide-react"
import { ImportReport, ImportStats } from "@/components/api/notifications/notification-types"
import ImportStatsTable from "./ImportStatsTable"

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

export default function ImportReportContent({ report }: { report: ImportReport }) {

    return (
        <>
            <ImportStatsTable stats={countReportItems(report)} />
            {/* opens the details popup once that's built */}
            <div className="mt-2">
                <button type="button" className="inline-flex cursor-pointer items-center gap-0.5 text-sm font-medium text-sky-800 underline-offset-2 hover:underline">
                    Details <ChevronRight className="size-4" />
                </button>
            </div>
        </>
    )
}
