import { cn } from "@/lib/utils"
import { ImportStats } from "@/components/api/notifications/notification-types"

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

export default function ImportStatsTable({ stats }: { stats: ImportStats }) {

    return (
        <table className="mt-2 w-full max-w-xs text-sm">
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
