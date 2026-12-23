import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useState, type SubmitEvent } from 'react';
import { ApiError, type Team } from '../api/client';
import { useClient } from '../auth/session';
import { dollarsToMicros, microsToDollars } from '../format/money';
import { ErrorText, Field } from '../ui/Field';

interface TeamFormProps {
  /** The team to change; a new team when left out. */
  team?: Team;
  onDone: (team: Team) => void;
  onCancel: () => void;
}

type Errors = Partial<Record<'slug' | 'name' | 'rps' | 'burst' | 'budget', string>>;

/** TeamForm creates a team, or changes a team's limits and budget. */
export function TeamForm({ team, onDone, onCancel }: TeamFormProps) {
  const client = useClient();
  const queries = useQueryClient();
  const [slug, setSlug] = useState(team?.slug ?? '');
  const [name, setName] = useState(team?.name ?? '');
  const [rps, setRps] = useState(String(team?.rps ?? 10));
  const [burst, setBurst] = useState(String(team?.burst ?? 20));
  const [budget, setBudget] = useState(team ? microsToDollars(team.budget_micros) : '0');
  const [errors, setErrors] = useState<Errors>({});

  const save = useMutation({
    mutationFn: (limits: { rps: number; burst: number; budget_micros: number }) =>
      team?.id ? client.updateTeam(team.id, limits) : client.createTeam({ slug, name, ...limits }),
    onSuccess: async (saved) => {
      await queries.invalidateQueries({ queryKey: ['teams'] });
      onDone(saved);
    },
    onError: (error) => {
      if (error instanceof ApiError) {
        const fields = error.fieldErrors();
        setErrors({
          slug: fields.slug,
          name: fields.name,
          rps: fields.rps,
          burst: fields.burst,
          budget: fields.budget_micros,
        });
      }
    },
  });

  function submit(event: SubmitEvent<HTMLFormElement>) {
    event.preventDefault();
    const budgetMicros = dollarsToMicros(budget);
    if (Number.isNaN(budgetMicros)) {
      setErrors({ budget: 'Enter an amount in dollars, for example 250 or 12.50.' });
      return;
    }
    setErrors({});
    save.mutate({ rps: Number(rps), burst: Number(burst), budget_micros: budgetMicros });
  }

  const fieldMessages = Object.values(errors).some(Boolean);
  return (
    <form
      onSubmit={submit}
      aria-label={team ? 'Edit team' : 'New team'}
      className="space-y-3 rounded-lg border border-slate-200 bg-white p-4"
    >
      <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
        <Field
          label="Slug"
          value={slug}
          disabled={Boolean(team)}
          required
          error={errors.slug}
          hint="3-40 lowercase letters, digits and hyphens"
          onChange={(e) => {
            setSlug(e.target.value);
          }}
        />
        <Field
          label="Name"
          value={name}
          disabled={Boolean(team)}
          required
          error={errors.name}
          onChange={(e) => {
            setName(e.target.value);
          }}
        />
        <Field
          label="Requests per second"
          type="number"
          min={1}
          value={rps}
          error={errors.rps}
          onChange={(e) => {
            setRps(e.target.value);
          }}
        />
        <Field
          label="Burst"
          type="number"
          min={1}
          value={burst}
          error={errors.burst}
          onChange={(e) => {
            setBurst(e.target.value);
          }}
        />
        <Field
          label="Monthly budget (USD)"
          inputMode="decimal"
          value={budget}
          error={errors.budget}
          hint="0 means no budget"
          onChange={(e) => {
            setBudget(e.target.value);
          }}
        />
      </div>
      {!fieldMessages && <ErrorText error={save.error} />}
      <div className="flex gap-2">
        <button
          type="submit"
          disabled={save.isPending}
          className="rounded bg-slate-900 px-3 py-1.5 text-white disabled:opacity-50"
        >
          {team ? 'Save' : 'Create team'}
        </button>
        <button type="button" onClick={onCancel} className="rounded px-3 py-1.5 text-slate-600">
          Cancel
        </button>
      </div>
    </form>
  );
}
