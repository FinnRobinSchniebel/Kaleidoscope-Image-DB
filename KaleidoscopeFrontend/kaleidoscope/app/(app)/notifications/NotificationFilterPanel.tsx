'use client'

import { Suspense } from "react"
import Link from "next/link"
import { useSearchParams } from "next/navigation"
import { ChevronLeft } from "lucide-react"
import { cn } from "@/lib/utils"
import { NotificationCounts, needsAction, unreadTotal } from "@/components/api/notifications/getNotificationCounts-api"
import { notificationTypes } from "@/components/api/notifications/notification-types"
import { NotificationFilter } from "./notificationFeed"

const filters: NotificationFilter[] = ["all", ...notificationTypes]

const filterLabels: Record<NotificationFilter, string> = {
    all: "All",
    import_report: "Imports",
    suggested_merge: "Merges",
    pending_image_update: "Updates",
}

type CountTone = "info" | "action"

function countFor(filter: NotificationFilter, counts: NotificationCounts | null): number {

    return filter === "all" ? unreadTotal(counts) : counts?.unread[filter] ?? 0
}

// All takes the bell's colour: amber while a decision is waiting
function countTone(filter: NotificationFilter, counts: NotificationCounts | null): CountTone {

    if (filter === "all") return needsAction(counts) ? "action" : "info"

    return filter === "import_report" ? "info" : "action"
}

const countToneClass: Record<CountTone, string> = {
    info: "border-sky-500/60 text-sky-500",
    action: "border-amber-500/60 text-amber-500",
}

function CountBox({ count, tone }: { count: number, tone: CountTone }) {

    if (!count) return null

    return (
        <span className={cn(
            "absolute -top-2 left-full ml-1 flex h-4 min-w-4 items-center justify-center rounded-[4px] border-2 px-1 text-[10px] font-bold leading-none tabular-nums md:h-5 md:min-w-5 md:rounded-[5px] md:text-xs",
            countToneClass[tone],
        )}>
            {count > 99 ? "99+" : count}
        </span>
    )
}

interface FilterButtonProps {
    label: string
    count: number
    tone: CountTone
    active: boolean
    onClick: () => void
}

function FilterButton({ label, count, tone, active, onClick }: FilterButtonProps) {

    return (
        <button
            aria-pressed={active}
            onClick={onClick}
            className={cn(
                "relative flex min-w-0 flex-1 cursor-pointer items-center justify-center px-2 pt-4 pb-3 hover:bg-secondary/20 md:p-3 md:pt-4",
                "before:absolute before:inset-y-2 before:left-0 before:w-px before:bg-primary/20",
                active ? "font-bold" : "font-normal",
            )}
        >
            {/* font-size, not scale: scaled text is blurry while it moves */}
            <span className={cn(
                "relative transition-[font-size] duration-300 ease-out motion-reduce:transition-none",
                active ? "text-[15px] md:text-lg" : "text-[13px] md:text-base",
                "leading-5 md:leading-6",
            )}>
                {label}
                <CountBox count={count} tone={tone} />
            </span>
        </button>
    )
}

// same-site paths only; browsers read "/\host" as "//host"
function backTarget(from: string | null): string {

    if (from?.startsWith("/") && from[1] !== "/" && from[1] !== "\\") return from

    return "/"
}

function BackButton() {

    return <BackLink href={backTarget(useSearchParams().get("from"))} />
}

function BackLink({ href }: { href: string }) {

    return (
        <Link
            href={href}
            aria-label="Back"
            className="m-1 inline-flex w-fit shrink-0 items-center gap-1 self-center rounded-md border border-primary/15 bg-accent p-1.5 text-sm font-medium shadow-xs shadow-primary/60 hover:bg-accent/30 md:m-2 md:px-3"
        >
            <ChevronLeft className="size-4" />
            <span className="hidden md:inline">Back</span>
        </Link>
    )
}

interface NotificationGroupsProps {
    active: NotificationFilter
    counts: NotificationCounts | null // null until the counts API answers
    onSelect: (filter: NotificationFilter) => void
}

export default function NotificationFilterPanel({ active, counts, onSelect }: NotificationGroupsProps) {

    const activeIndex = filters.indexOf(active)

    // only the back link waits on the search params, so the filters render immediately
    return (
        <div className="sticky top-2 z-10 mt-2 flex h-(--filter-h) shrink-0 items-stretch overflow-hidden rounded-md border border-white/25 bg-primary-foreground/20 inset-shadow-[0_1px_0] inset-shadow-highlight/40 shadow-[0_2px_8px] shadow-shade/10 backdrop-blur-xl md:mx-3">
            <Suspense fallback={<BackLink href="/" />}>
                <BackButton />
            </Suspense>
            <div className="relative flex min-w-0 flex-1">
                {/* the buttons share the width equally, so each step is the highlight's own width */}
                <span
                    aria-hidden
                    className="absolute inset-y-0 left-0 bg-accent transition-[translate] duration-300 ease-out motion-reduce:transition-none"
                    style={{ width: `${100 / filters.length}%`, translate: `${activeIndex * 100}%` }}
                />
                {filters.map(filter => (
                    <FilterButton
                        key={filter}
                        label={filterLabels[filter]}
                        count={countFor(filter, counts)}
                        tone={countTone(filter, counts)}
                        active={filter === active}
                        onClick={() => onSelect(filter)}
                    />
                ))}
            </div>
        </div>
    )
}
