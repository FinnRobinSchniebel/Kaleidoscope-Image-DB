'use client'

import Link from "next/link"
import { usePathname, useSearchParams } from "next/navigation"
import HatBell from "./HatBell"

export type NotificationDotKind = "info" | "action" | "alert"

const dotColors: Record<NotificationDotKind, string> = {
    info: "bg-sky-400",
    action: "bg-amber-400",
    alert: "bg-red-500",
}

interface props {
    dot?: NotificationDotKind
    count?: number
}

function badgeLabel(dot: NotificationDotKind | undefined, count: number): string {

    if (!dot) return "Notifications"

    return count > 0 ? `Notifications, ${count} new` : "Notifications, new"
}

export default function NotificationIcon({ dot, count = 0 }: props) {

    const query = useSearchParams().toString()
    const from = usePathname() + (query ? `?${query}` : "")

    const showCount = dot !== undefined && count > 1
    const badgeShape = showCount
        ? "-top-1.5 -left-1.5 h-4 min-w-4 px-1 md:h-5 md:min-w-5 rounded-[4px] md:rounded-[5px]"
        : "-top-0.5 -left-0.5 h-2.5 min-w-2.5 md:h-3.5 md:min-w-3.5 rounded-[5px] md:rounded-[7px]"

    return (
        <>
            <Link href={`/notifications?from=${encodeURIComponent(from)}`} aria-label={badgeLabel(dot, count)} className="sticky flex top-3 right-3 md:top-5 lg:right-5 p-1 md:p-2 rounded-full border-2 border-secondary/30 bg-accent 
            inset-shadow-[0_1px_0] inset-shadow-highlight/55 shadow-[0_3px_6px] shadow-shade/20 hover:shadow-shade/50
            after:absolute after:-inset-[2px] after:rounded-full after:pointer-events-none after:shadow-[0_0_0_12px] after:shadow-highlight/0 after:transition-shadow after:duration-1000 after:ease-out active:after:shadow-[0_0_0_0] 
            active:after:shadow-highlight/70 active:after:transition-none">

                <span aria-hidden className={`absolute z-10 flex items-center justify-center overflow-hidden 
                    inset-shadow-[0_1px_0] inset-shadow-highlight/50 shadow-[0_1px_2px] shadow-shade/35 
                    text-[10px] md:text-xs font-bold leading-none tabular-nums 
                    transition-[scale,background-color,top,left,height,min-width,padding,border-radius] duration-300 ease-out 
                    ${badgeShape} ${dot ? `scale-100 ${dotColors[dot]}` : "scale-0"}`}>
                    {showCount && (count > 99 ? "99+" : count)}
                </span>

                <span className={`grid size-4 md:size-10 xl:size-8 drop-shadow-[0_1px_1px] drop-shadow-shade/45 transition-[scale] duration-500 ease-out ${dot ? "scale-130" : "scale-100"}`}>
                    <HatBell className="[grid-area:1/1] size-full stroke-secondary" />
                    <HatBell className={`[grid-area:1/1] size-full stroke-secondary fill-secondary transition-[clip-path] duration-500 ease-out 
                        ${dot ? "[clip-path:circle(52%_at_50%_42%)]" : "[clip-path:circle(0%_at_50%_42%)]"}`} />
                </span>
            </Link>
        </>
    )
}