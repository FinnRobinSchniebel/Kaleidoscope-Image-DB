import { ReactNode } from "react"
import { ChevronDown } from "lucide-react"
import { cn } from "@/lib/utils"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { NotificationHeader, StatusBell, notificationBoxClass } from "./NotificationCard"

export interface ImportStats {
    added: number
    updated: number
    pending: number
    skipped: number
    failed: number
    missing: number
    unchanged: number
}

const statRows: [string, keyof ImportStats][] = [
    ["Added", "added"],
    ["Updated", "updated"],
    ["Pending", "pending"],
    ["Skipped", "skipped"],
    ["Failed", "failed"],
    ["Missing", "missing"],
    ["Unchanged", "unchanged"],
]

const alarmingStats: (keyof ImportStats)[] = ["failed", "missing"]

// ml-7.5 is the chevron plus its gap, so the table starts under the bell
function ImportStatsTable({ stats }: { stats: ImportStats }) {

    return (
        <table className="mt-2 ml-7.5 w-[calc(100%-1.875rem)] max-w-xs text-sm">
            <tbody>
                {statRows.map(([label, key]) => (
                    <tr key={key} className={cn(
                        "border-b border-primary/10 last:border-0",
                        !stats[key] ? "text-primary/40" : alarmingStats.includes(key) && "text-red-700",
                    )}>
                        <td className="py-1 pr-6">{label}</td>
                        <td className="py-1 text-right font-semibold tabular-nums">{stats[key]}</td>
                    </tr>
                ))}
            </tbody>
        </table>
    )
}

interface ImportSummaryProps {
    title: string
    sub?: string
    state: ReactNode
    time: ReactNode
    stats: ImportStats
    unread: boolean
    live?: boolean
    children?: ReactNode // shown under the stats when open
}

export default function ImportSummary({ title, sub, state, time, stats, unread, live = false, children }: ImportSummaryProps) {

    const lead = (
        <>
            <ChevronDown className="size-5 shrink-0 transition-[rotate] duration-200 group-data-[state=open]:rotate-180" />
            <StatusBell tone={live ? "live" : "info"} unread={unread || live} />
        </>
    )

    return (
        <Collapsible className={cn("group", notificationBoxClass(unread && !live))}>
            <CollapsibleTrigger className="block w-full cursor-pointer select-none text-left">
                <NotificationHeader lead={lead} title={title} sub={sub} state={state} time={time} />
            </CollapsibleTrigger>
            <CollapsibleContent className="overflow-hidden data-[state=open]:animate-collapsible-down data-[state=closed]:animate-collapsible-up">
                <ImportStatsTable stats={stats} />
                {children}
            </CollapsibleContent>
        </Collapsible>
    )
}
