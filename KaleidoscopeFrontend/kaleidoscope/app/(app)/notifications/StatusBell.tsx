import { cn } from "@/lib/utils"
import HatBell from "@/components/KscopeSharedUI/notifications/HatBell"

export type BellTone = "info" | "action" | "invalid" | "live"

const bellColors: Record<BellTone, { unread: string, read: string }> = {
    info: { unread: "fill-sky-400 stroke-sky-400", read: "fill-none stroke-sky-500" },
    action: { unread: "fill-amber-400 stroke-amber-400", read: "fill-none stroke-amber-500" },
    invalid: { unread: "fill-none stroke-primary/40", read: "fill-none stroke-primary/40" },
    live: { unread: "fill-emerald-400 stroke-emerald-400 animate-pulse", read: "fill-emerald-400 stroke-emerald-400 animate-pulse" },
}

interface StatusBellProps {
    tone: BellTone
    unread: boolean
    className?: string
}

export default function StatusBell({ tone, unread, className }: StatusBellProps) {

    // opacity on the paths, not the svg, since animate-pulse animates the svg's own opacity
    return (
        <HatBell aria-hidden className={cn(
            "size-6 shrink-0 drop-shadow-[0_1px_1px] drop-shadow-shade/30 *:opacity-60",
            unread ? bellColors[tone].unread : bellColors[tone].read,
            className,
        )} />
    )
}
