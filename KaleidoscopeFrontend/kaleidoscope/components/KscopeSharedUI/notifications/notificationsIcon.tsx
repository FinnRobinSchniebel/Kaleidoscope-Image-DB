import HatBell from "./HatBell"

export type NotificationDotKind = "info" | "action" | "alert"

const dotColors: Record<NotificationDotKind, string> = {
    info: "bg-sky-400",
    action: "bg-amber-400",
    alert: "bg-red-500",
}

interface props {
    dot?: NotificationDotKind
}


export default function NotificationIcon({ dot }: props) {

    return (
        <>
            <button aria-label={dot ? "Notifications, new" : "Notifications"} className="sticky top-3 right-3 md:top-5 lg:right-5 p-1 md:p-2 rounded-full border-2 border-secondary/30 bg-accent 
            inset-shadow-[0_1px_0_rgb(255_255_255/0.55)] shadow-[0_3px_6px_rgb(0_0_0/0.2)] hover:shadow-[0_3px_6px_rgb(0_0_0/0.5)]
            after:absolute after:-inset-[2px] after:rounded-full after:pointer-events-none after:shadow-[0_0_0_12px_rgb(255_255_255/0)] after:transition-shadow after:duration-1000 after:ease-out active:after:shadow-[0_0_0_0_rgb(255_255_255/0.7)] active:after:transition-none">

                <span aria-hidden className={`absolute -top-0.5 -left-0.5 size-2.5 md:size-3.5 rounded-full border border-secondary/70 inset-shadow-[0_1px_0_rgb(255_255_255/0.5)] shadow-[0_1px_2px_rgb(0_0_0/0.35)] transition-[scale,background-color] duration-300 ease-out ${dot ? `scale-100 ${dotColors[dot]}` : "scale-0"}`} />

                <span className="grid size-4 md:size-10 xl:size-8 drop-shadow-[0_1px_1px_rgb(0_0_0/0.45)]">
                    <HatBell className="[grid-area:1/1] size-full stroke-secondary" />
                    <HatBell className={`[grid-area:1/1] size-full stroke-secondary fill-secondary transition-[clip-path] duration-500 ease-out ${dot ? "[clip-path:circle(52%_at_50%_42%)]" : "[clip-path:circle(0%_at_50%_42%)]"}`} />
                </span>
            </button>
        </>
    )
}