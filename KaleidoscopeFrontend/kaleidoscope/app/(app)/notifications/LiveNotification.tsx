'use client'

import { cn } from "@/lib/utils"
import { ImportStats } from "@/components/api/notification-types"
import ImportStatsTable from "./ImportStatsTable"
import NotificationCard from "./NotificationCard"
import { LiveImport } from "./placeholderNotifications"
import StatusBell from "./StatusBell"
import { DOCK_MS, useLiveDock } from "./useLiveDock"

// items whose outcome is settled; pending, failed and missing still need attention
function countDoneItems(stats: ImportStats): number {

    return stats.added + stats.updated + stats.skipped + stats.unchanged
}

function countAllItems(stats: ImportStats): number {

    return Object.values(stats).reduce((sum, n) => sum + n, 0)
}

function liveImportTitle(live: LiveImport): string {

    return `${live.origin} ${live.kind === "sync" ? "sync" : "upload"}`
}

function LiveImportCard({ live }: { live: LiveImport }) {

    return (
        <NotificationCard
            tone="live"
            unread={false}
            title={liveImportTitle(live)}
            state={<span className="text-sm font-medium tabular-nums text-emerald-800">{countDoneItems(live.stats)} / {live.total}</span>}
            date={live.started}
        >
            <ImportStatsTable stats={live.stats} />
        </NotificationCard>
    )
}

function LiveTitle({ count }: { count: number }) {

    return (
        <span className="flex items-center gap-2 px-1 text-left text-sm font-semibold">
            <span className="relative flex size-2.5">
                <span className="absolute inline-flex size-full animate-ping rounded-full bg-emerald-400 opacity-75" />
                <span className="relative inline-flex size-2.5 rounded-full bg-emerald-500" />
            </span>
            Live
            <span className="font-normal text-primary/60">· {count} running</span>
        </span>
    )
}

// The full panel scrolls with the list. The dock is a zero-height anchor sticky
// on the nav's top edge, holding the compact panel that takes over from it.
export default function LiveImports({ imports }: { imports: LiveImport[] }) {

    const { mode, panelRef, itemsRef, anchorRef, dockRef, contentRef } = useLiveDock()

    return (
        <>
            <section ref={panelRef} className={cn(
                "flex flex-col gap-3 rounded-md border border-white/30 bg-primary-foreground/30 p-2 backdrop-blur-md inset-shadow-[0_1px_0] inset-shadow-highlight/60 shadow-[0_4px_14px] shadow-shade/15",
                mode !== "panel" && "invisible",
            )}>
                <LiveTitle count={imports.length} />
                <div ref={itemsRef} className="flex flex-col gap-3">
                    {imports.map(live => <LiveImportCard key={live.id} live={live} />)}
                </div>
            </section>

            <div ref={anchorRef} className="sticky bottom-(--nav-h) z-20 -mt-3 h-0">
                <button
                    ref={dockRef}
                    data-docked={mode === "docked"}
                    onClick={() => window.scrollTo({ top: document.documentElement.scrollHeight, behavior: "smooth" })}
                    style={{ transitionDuration: `${DOCK_MS}ms` }}
                    className={cn(
                        "group absolute inset-x-0 bottom-0 block cursor-pointer overflow-hidden rounded-t-3xl border border-b-0 border-white/30 bg-primary-foreground/30 text-left text-sm font-normal backdrop-blur-md inset-shadow-[0_1px_0] inset-shadow-highlight/60 transition-[height,background-color] ease-out data-[docked=true]:bg-primary-foreground/80",
                        mode === "panel" && "invisible",
                    )}
                >
                    <span ref={contentRef} className="flex flex-col gap-1.5 p-3">
                        <LiveTitle count={imports.length} />
                        <span className="flex flex-col gap-1.5 opacity-0 transition-opacity duration-200 group-data-[docked=true]:opacity-100 group-data-[docked=true]:delay-100">
                            {imports.map(live => (
                                <span key={live.id} className="flex min-w-0 items-center gap-2">
                                    <StatusBell tone="live" unread className="size-5" />
                                    <span className="truncate font-semibold">{liveImportTitle(live)}</span>
                                    <span className="shrink-0 tabular-nums text-primary/70">{countAllItems(live.stats)} items</span>
                                </span>
                            ))}
                        </span>
                    </span>
                </button>
            </div>
        </>
    )
}
