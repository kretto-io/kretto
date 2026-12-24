import { Link } from 'react-router-dom';
import { theme as antdTheme } from 'antd';
import type { ReactNode } from 'react';

interface EntityLinkProps {
  to: string;
  children: ReactNode;
  /**
   * The key entity of the row (Job / Action / CronJob / Execution name): drawn as a "name" —
   * mono and a neutral colour — rather than as a link. Relation links in the same tables stay
   * blue, and by colour you can immediately tell what leads to another section and what is just a name.
   */
  entity?: boolean;
}

export function EntityLink({ to, children, entity = false }: EntityLinkProps) {
  // colorLink — a theme token: in the dark theme the colour is lighter than the hardcoded #1677ff.
  const { token } = antdTheme.useToken();

  if (entity) {
    return (
      <Link to={to} className="app-entity">
        {children}
      </Link>
    );
  }

  return (
    <Link to={to} style={{ color: token.colorLink }}>
      {children}
    </Link>
  );
}
