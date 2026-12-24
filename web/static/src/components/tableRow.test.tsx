/// <reference types="vitest" />

import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { Table } from 'antd';
import { rowClickProps } from './tableRow';

type Row = { name: string };

/** A row as in a real table: a link in the key cell + an action button. */
function renderTable(onOpen: (path: string) => void) {
  return render(
    <Table
      dataSource={[{ name: 'job-1' }] as Row[]}
      rowKey="name"
      pagination={false}
      onRow={(record) => rowClickProps(`/jobs/${record.name}`, onOpen)}
      columns={[
        {
          title: 'Name',
          dataIndex: 'name',
          render: (name: string) => <a href={`/jobs/${name}`}>{name}</a>,
        },
        {
          title: 'Actions',
          render: () => (
            <>
              <button type="button">Row actions</button>
              {/* antd renders the Dropdown menu into parentNode — that is, inside this cell.
                  The same DOM fragment is needed to catch the bubbling bug in a unit test. */}
              <div className="ant-dropdown">
                <ul className="ant-dropdown-menu" role="menu">
                  <li className="ant-dropdown-menu-item" role="menuitem">
                    Delete
                  </li>
                </ul>
              </div>
            </>
          ),
        },
      ]}
    />,
  );
}

// rowClickProps makes a table row navigate to its detail page while clicks on interactive
// children — links, buttons and antd menus rendered inside the row cell — must not trigger
// that navigation.
describe('rowClickProps', () => {
  it('opens the detail page when the row itself is clicked', () => {
    const onOpen = vi.fn();
    renderTable(onOpen);

    fireEvent.click(screen.getByText('job-1').closest('tr')!);

    expect(onOpen).toHaveBeenCalledWith('/jobs/job-1');
  });

  it('ignores clicks on links and buttons inside the row', () => {
    const onOpen = vi.fn();
    renderTable(onOpen);

    // The link and the action button behave on their own: the row must not fire a second time.
    fireEvent.click(screen.getByRole('link', { name: 'job-1' }));
    fireEvent.click(screen.getByRole('button', { name: 'Row actions' }));

    expect(onOpen).not.toHaveBeenCalled();
  });

  it('ignores clicks on row menu items (antd renders the menu inside the row)', () => {
    const onOpen = vi.fn();
    renderTable(onOpen);

    // The Dropdown menu renders into parentNode — inside the row cell. A click on an item
    // must not bubble up to <tr> and navigate to the card.
    fireEvent.click(screen.getByRole('menuitem', { name: 'Delete' }));

    expect(onOpen).not.toHaveBeenCalled();
  });

  it('makes the row non-clickable when there is no target page', () => {
    // No name — no path: the row must not navigate to /jobs/undefined.
    expect(rowClickProps(undefined, vi.fn())).toEqual({});
    expect(rowClickProps('', vi.fn())).toEqual({});
  });
});
