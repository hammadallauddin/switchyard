import { NavLink, Outlet } from 'react-router';
import { useSession } from '../auth/session';

const links = [
  { to: '/', label: 'Overview', end: true },
  { to: '/teams', label: 'Teams', end: false },
  { to: '/reports', label: 'Reports', end: false },
];

/** AppShell is the navigation around every page. */
export function AppShell() {
  const { signOut } = useSession();
  return (
    <div className="min-h-screen">
      <header className="border-b border-slate-200 bg-white">
        <nav className="mx-auto flex max-w-6xl items-center gap-6 px-6 py-3" aria-label="Main">
          <span className="font-semibold">Switchyard</span>
          {links.map((link) => (
            <NavLink
              key={link.to}
              to={link.to}
              end={link.end}
              className={({ isActive }) =>
                isActive ? 'font-medium text-slate-900' : 'text-slate-500 hover:text-slate-900'
              }
            >
              {link.label}
            </NavLink>
          ))}
          <button
            type="button"
            onClick={signOut}
            className="ml-auto text-sm text-slate-500 hover:text-slate-900"
          >
            Sign out
          </button>
        </nav>
      </header>
      <main className="mx-auto max-w-6xl px-6 py-6">
        <Outlet />
      </main>
    </div>
  );
}
