import { useEffect, useRef, useState } from "react";
import { NavLink, useLocation } from "react-router";
import { Layers, BookOpen, ArrowUpRight, ChevronDown } from "lucide-react";

import { cn } from "@/lib/utils";
import { NAV_GROUPS } from "@/lib/navigation";
import { DOCS_HOME } from "@/lib/docsLinks";

const COLLAPSED_KEY = "recurso.sidebar.collapsedGroups";

function readCollapsedGroups() {
  try {
    const raw = window.localStorage?.getItem(COLLAPSED_KEY);
    const parsed = raw ? JSON.parse(raw) : [];
    return Array.isArray(parsed) ? parsed : [];
  } catch {
    return [];
  }
}

function groupContainsPath(group, pathname) {
  return group.items.some((item) =>
    item.end
      ? pathname === item.to
      : pathname === item.to || (item.to !== "/" && pathname.startsWith(item.to + "/"))
  );
}

function SidebarItem({ to, label, icon: Icon, end, onNavigate }) {
  const linkRef = useRef(null);
  const { pathname } = useLocation();
  const matches = end
    ? pathname === to
    : pathname === to || (to !== "/" && pathname.startsWith(to + "/"));

  useEffect(() => {
    if (matches && typeof linkRef.current?.scrollIntoView === "function") {
      linkRef.current.scrollIntoView({ block: "nearest" });
    }
  }, [matches]);

  return (
    <NavLink
      ref={linkRef}
      to={to}
      end={end}
      onClick={onNavigate}
      className={({ isActive }) =>
        cn(
          "group relative flex items-center gap-2.5 rounded-md px-3 py-1.5 text-sm font-medium transition-colors",
          isActive
            ? "bg-primary/10 text-primary"
            : "text-muted-foreground hover:bg-muted hover:text-foreground"
        )
      }
    >
      {({ isActive }) => (
        <>
          {/* Active indicator — an accent bar flush at the sidebar's left rail
              edge (emerald on the white gutter, so it actually reads), that
              scales in as the item becomes current. transform-only; as the
              active route moves, the old bar scales out and the new one in, so
              the indicator reads as moving between items. -left-3 reaches the
              nav's padding-box edge (the rail edge) without being clipped by
              the nav's overflow. */}
          <span
            aria-hidden="true"
            className={cn(
              "absolute -left-3 top-1/2 h-5 w-1 -translate-y-1/2 origin-center rounded-r-full bg-primary transition-transform duration-fast ease-standard",
              isActive ? "scale-y-100" : "scale-y-0"
            )}
          />
          <Icon
            className={cn(
              "h-4 w-4 shrink-0",
              isActive ? "text-primary" : "text-subtle group-hover:text-foreground"
            )}
          />
          <span className="truncate">{label}</span>
        </>
      )}
    </NavLink>
  );
}

/**
 * NavList — the grouped destination list, shared verbatim between the
 * desktop sidebar and the mobile drawer so the two can never diverge.
 * Groups are collapsible (persisted in localStorage); the group containing the
 * active route always stays open so navigation never hides where you are.
 * `onNavigate` lets the drawer close itself when a destination is chosen.
 */
export function NavList({ onNavigate }) {
  const { pathname } = useLocation();
  const [collapsed, setCollapsed] = useState(readCollapsedGroups);

  const toggleGroup = (label) => {
    setCollapsed((prev) => {
      const next = prev.includes(label)
        ? prev.filter((g) => g !== label)
        : [...prev, label];
      try {
        window.localStorage?.setItem(COLLAPSED_KEY, JSON.stringify(next));
      } catch {
        /* storage unavailable — session-only toggle */
      }
      return next;
    });
  };

  return (
    <nav aria-label="Primary" className="flex-1 overflow-y-auto px-3 py-4">
      {NAV_GROUPS.map((group, i) => {
        const isCollapsed =
          Boolean(group.label) &&
          collapsed.includes(group.label) &&
          !groupContainsPath(group, pathname);
        return (
          <div key={group.label || i} className="mb-5 last:mb-0">
            {group.label && (
              <button
                type="button"
                onClick={() => toggleGroup(group.label)}
                aria-expanded={!isCollapsed}
                className="mb-1.5 flex w-full items-center justify-between rounded px-3 py-0.5 text-left text-xs font-semibold uppercase tracking-wider text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                <span>{group.label}</span>
                <ChevronDown
                  aria-hidden="true"
                  className={cn(
                    "h-3 w-3 text-subtle transition-transform duration-fast",
                    isCollapsed && "-rotate-90"
                  )}
                />
              </button>
            )}
            {!isCollapsed && (
              <div className="space-y-0.5">
                {group.items.map((item) => (
                  <SidebarItem key={item.to} {...item} onNavigate={onNavigate} />
                ))}
              </div>
            )}
          </div>
        );
      })}
    </nav>
  );
}

export function Brand() {
  return (
    <div className="flex h-16 shrink-0 items-center gap-2.5 border-b border-border px-5">
      <div className="flex h-7 w-7 items-center justify-center rounded-md bg-primary text-primary-foreground">
        <Layers className="h-4 w-4" />
      </div>
      <span className="text-sm font-semibold tracking-tight text-foreground">
        Recurso
      </span>
    </div>
  );
}

export function DocsFooterLink() {
  return (
    <div className="shrink-0 border-t border-border p-3">
      <a
        href={DOCS_HOME}
        target="_blank"
        rel="noopener noreferrer"
        className="group flex items-center gap-2.5 rounded-md px-3 py-1.5 text-sm font-medium text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
      >
        <BookOpen className="h-4 w-4 shrink-0 text-subtle group-hover:text-foreground" />
        <span className="flex-1 truncate">Documentation</span>
        <ArrowUpRight className="h-3.5 w-3.5 text-subtle/60 group-hover:text-subtle" />
      </a>
    </div>
  );
}

/**
 * Desktop sidebar. Hidden below lg — the mobile drawer (DashboardLayout)
 * renders the same NavList behind a hamburger instead, so the 240px rail
 * never consumes a phone viewport (audit R1).
 */
export function Sidebar() {
  return (
    <aside className="hidden h-full w-60 flex-col border-r border-border bg-background lg:flex">
      <Brand />
      <NavList />
      <DocsFooterLink />
    </aside>
  );
}

export default Sidebar;
