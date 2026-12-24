import { ReactNode } from "react"
import { ChevronDown } from "lucide-react"
import { cn } from "@/lib/utils"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import StatusBell, { BellTone } from "./StatusBell"

function formatDay(date: Date): string {

    return date.toLocaleDateString("en-US", { month: "short", day: "numeric" })
}

function formatClock(date: Date): string {

    return date.toLocaleTimeString("en-US", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" })
}

interface NotificationTimeProps {
    date: string
    live: boolean
}

function NotificationTime({ date, live }: NotificationTimeProps) {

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

export interface NotificationCardProps {
    tone: BellTone
    unread: boolean
    title: string
    sub?: string
    state?: ReactNode
    date: string
    disabled?: boolean // button cards only
    children?: ReactNode // makes the card expand to show them, instead of being a button
}

export default function NotificationCard({ tone, unread, title, sub, state, date, disabled = false, children }: NotificationCardProps) {

    // unread colours each outer shadow itself: a shadow-color utility would recolour both layers
    const boxClass = cn(
        "rounded-md p-1 text-left font-normal border-white/25 transition-colors hover:bg-secondary/30",
        unread && !disabled
            ? "bg-linear-to-b from-secondary/60 to-secondary/25 inset-shadow-[0_1px_0] inset-shadow-sky-300/50 shadow-[0_2px_6px_rgb(0_0_0/0.1),0_-1px_0_var(--color-sky-200)]"
            : "bg-accent inset-shadow-[0_1px_0] inset-shadow-highlight/40 shadow-[0_2px_6px] shadow-shade/10",
    )

    // spans only: it renders inside a button
    const header = (
        <span className="grid grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-3 md:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)]">
            <span className="flex min-w-0 items-center gap-2.5">
                {/* without a chevron, an empty space its size keeps the bells lined up */}
                {children
                    ? <ChevronDown className="size-5 shrink-0 transition-[rotate] duration-200 group-data-[state=open]:rotate-180" />
                    : <span className="size-5 shrink-0" />}
                <StatusBell tone={tone} unread={unread} />
                <span className="min-w-0 [overflow-wrap:anywhere]">
                    <span className="block font-semibold">{title}</span>
                    {sub && <span className="block text-sm text-primary/75">{sub}</span>}
                </span>
            </span>
            <span className="justify-self-center">{state}</span>
            <span className="justify-self-end text-right text-sm tabular-nums text-primary/60">
                <NotificationTime date={date} live={tone === "live"} />
            </span>
        </span>
    )

    if (!children) {
        return (
            <button
                type="button"
                disabled={disabled}
                className={cn(boxClass, "w-full cursor-pointer disabled:pointer-events-none disabled:opacity-60 disabled:grayscale")}
            >
                {header}
            </button>
        )
    }

    // pl-7.5 is the chevron plus its gap, so the content starts under the bell
    return (
        <Collapsible className={cn("group", boxClass)}>
            <CollapsibleTrigger className="block w-full cursor-pointer select-none text-left">
                {header}
            </CollapsibleTrigger>
            <CollapsibleContent className="overflow-hidden pl-7.5 data-[state=open]:animate-collapsible-down data-[state=closed]:animate-collapsible-up">
                {children}
            </CollapsibleContent>
        </Collapsible>
    )
}
