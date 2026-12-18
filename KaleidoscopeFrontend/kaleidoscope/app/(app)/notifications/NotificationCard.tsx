import { ReactNode } from "react"
import { cn } from "@/lib/utils"
import HatBell from "@/components/KscopeSharedUI/notifications/HatBell"

export function notificationBoxClass(unread: boolean): string {

    // unread colours each outer shadow itself: a shadow-color utility would recolour both layers
    return cn(
        "rounded-2xl p-3 text-left font-normal border-white/25",
        unread
            ? "bg-linear-to-b from-secondary/60 to-secondary/25 inset-shadow-[0_1px_0] inset-shadow-sky-300/50 shadow-[0_2px_6px_rgb(0_0_0/0.1),0_-1px_0_var(--color-sky-200)]"
            : "bg-accent inset-shadow-[0_1px_0] inset-shadow-highlight/40 shadow-[0_2px_6px] shadow-shade/10",
    )
}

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

export function StatusBell({ tone, unread, className }: StatusBellProps) {

    // opacity on the paths, not the svg, since animate-pulse animates the svg's own opacity
    return (
        <HatBell aria-hidden className={cn(
            "size-6 shrink-0 drop-shadow-[0_1px_1px] drop-shadow-shade/30 *:opacity-60",
            unread ? bellColors[tone].unread : bellColors[tone].read,
            className,
        )} />
    )
}

function formatDay(date: Date): string {

    return date.toLocaleDateString("en-US", { month: "short", day: "numeric" })
}

function formatClock(date: Date): string {

    return date.toLocaleTimeString("en-US", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" })
}

interface NotificationTimeProps {
    date: string
    live?: boolean
}

export function NotificationTime({ date, live = false }: NotificationTimeProps) {

    const parsed = new Date(date)

    // the server's timezone can differ from the browser's
    return (
        <span suppressHydrationWarning>
            <span className="max-md:block" suppressHydrationWarning>
                {live ? "started at" : formatDay(parsed)}
                {!live && <span className="max-md:hidden">,</span>}
            </span>
            {" "}{formatClock(parsed)}
        </span>
    )
}

interface NotificationHeaderProps {
    lead: ReactNode
    title: string
    sub?: string
    state?: ReactNode
    time: ReactNode
}

// spans only: it renders inside buttons
export function NotificationHeader({ lead, title, sub, state, time }: NotificationHeaderProps) {

    return (
        <span className="grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-3 md:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)]">
            <span className="flex min-w-0 items-center gap-2.5">
                {lead}
                <span className="min-w-0 [overflow-wrap:anywhere]">
                    <span className="block font-semibold">{title}</span>
                    {sub && <span className="block text-sm text-primary/75">{sub}</span>}
                </span>
            </span>
            <span className="justify-self-center">{state}</span>
            <span className="justify-self-end text-right text-sm tabular-nums text-primary/60">{time}</span>
        </span>
    )
}
