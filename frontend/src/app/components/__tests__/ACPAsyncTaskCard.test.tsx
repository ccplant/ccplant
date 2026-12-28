import { fireEvent, render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import ACPAsyncTaskCard from '../ACPAsyncTaskCard';

it('stops only the selected live task and lets the user retry a rejected stop', async () => {
  const stopLive = vi.fn().mockRejectedValueOnce(new Error('rejected')).mockResolvedValue(undefined);
  const stopHistorical = vi.fn();
  render(
    <>
      <ACPAsyncTaskCard timestamp="12:00" task={{ id: 'live', name: 'Index files', state: 'queued', canStop: true }} onStop={stopLive} />
      <ACPAsyncTaskCard timestamp="12:00" task={{ id: 'old', name: 'Check files', state: 'running', canStop: true, replayed: true }} onStop={stopHistorical} />
    </>,
  );

  expect(screen.getByText('Queued')).toBeInTheDocument();
  expect(screen.getByText('Running (history)')).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Stop Check files' })).not.toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Stop Index files' })).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole('button', { name: /Background task Index files/ }));
  const stop = screen.getByRole('button', { name: 'Stop Index files' });
  fireEvent.click(stop);
  expect(await screen.findByRole('alert')).toHaveTextContent('Could not stop');
  fireEvent.click(stop);
  expect(stop).toBeDisabled();
  expect(stopLive).toHaveBeenCalledTimes(2);
  expect(stopHistorical).not.toHaveBeenCalled();
});
