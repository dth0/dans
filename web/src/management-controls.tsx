import { useEffect, useRef, useState, type ReactNode } from "react";
import Alert from "@cloudscape-design/components/alert";
import Button from "@cloudscape-design/components/button";
import Modal, { type ModalProps } from "@cloudscape-design/components/modal";
import SpaceBetween from "@cloudscape-design/components/space-between";
import { APIError, queryPath, request } from "./api.ts";
import { Choice, Failure, Field, Pager, messageOf } from "./controls.tsx";
import type { Group, Identity, Page } from "./domain.ts";

export const managementPath = (kind: string, id: string) =>
  "/dans/" + kind + "/" + encodeURIComponent(id);
// Detail headings arrive after the route change, once their read finishes.
export function useDetailHeading(title: string | undefined) {
  useEffect(() => {
    if (!title) return;
    document.title = title + " · DANS";
    const frame = requestAnimationFrame(() => {
      const heading = document.querySelector<HTMLElement>("#main-content h1");
      if (heading) {
        heading.tabIndex = -1;
        heading.focus();
      }
    });
    return () => cancelAnimationFrame(frame);
  }, [title]);
}
export { queryPath };
// Retain one response page and cursor positions, never an accumulated collection.
export function usePage<T>(path: string) {
  const [position, setPosition] = useState({
    path,
    cursor: "",
    history: [] as string[],
  });
  const [result, setResult] = useState<{ path: string; page: Page<T> } | null>(
    null,
  );
  const [loading, setLoading] = useState(true),
    [error, setError] = useState(""),
    [revision, setRevision] = useState(0);
  const cursor = position.path === path ? position.cursor : "";
  const history = position.path === path ? position.history : [];
  const sequence = useRef(0);
  useEffect(() => {
    const controller = new AbortController(),
      current = ++sequence.current;
    setLoading(true);
    setError("");
    request<Page<T>>(queryPath(path, { limit: "100", cursor }), {
      signal: controller.signal,
    })
      .then((page) => {
        if (current === sequence.current && !controller.signal.aborted)
          setResult({ path, page });
      })
      .catch((error) => {
        if (!controller.signal.aborted) setError(managementError(error));
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [path, cursor, revision]);
  const page = result?.path === path ? result.page : null;
  return {
    items: page?.items ?? [],
    loading,
    error,
    reload: () => setRevision((value) => value + 1),
    pagination: (
      <Pager
        previous={!!history.length}
        next={!!page?.next_cursor}
        busy={loading || !!error}
        onPrevious={() =>
          setPosition({
            path,
            cursor: history.at(-1) || "",
            history: history.slice(0, -1),
          })
        }
        onNext={() => {
          if (page?.next_cursor)
            setPosition({
              path,
              cursor: page.next_cursor,
              history: [...history, cursor],
            });
        }}
      />
    ),
  };
}
export function managementError(error: unknown) {
  return error instanceof APIError && error.status === 403
    ? "Your current authority does not allow this action. Reload your profile to check your access. " +
        error.message
    : messageOf(error);
}
export function RemoteSelector({
  kind,
  label,
  value,
  onChange,
  enabledOnly = false,
}: {
  kind: "identities" | "groups";
  label: string;
  value: string;
  onChange: (id: string) => void;
  enabledOnly?: boolean;
}) {
  return (
    <RemoteSearchSelector<Identity | Group>
      path={"/dans/" + kind}
      prefixParam="handle_prefix"
      filters={{ enabled: enabledOnly ? "true" : "" }}
      prefixLabel={
        (kind === "identities" ? "Identity" : "Group") + " handle prefix"
      }
      noun={kind}
      label={label}
      value={value}
      onChange={onChange}
      options={(items) =>
        items.map((item) => ({
          value: item.id,
          label:
            (item.display_name || item.handle) +
            " (" +
            item.handle +
            ")" +
            (!item.enabled ? " · Disabled" : ""),
        }))
      }
    />
  );
}
// Searches a paged collection by prefix and keeps the chosen option visible
// after the page that contained it is replaced.
export function RemoteSearchSelector<T>({
  path,
  prefixParam,
  filters = {},
  prefixLabel,
  noun,
  label,
  value,
  onChange,
  options: toOptions,
}: {
  path: string;
  prefixParam: string;
  filters?: Record<string, string>;
  prefixLabel: string;
  noun: string;
  label: string;
  value: string;
  onChange: (id: string) => void;
  options: (items: T[]) => { value: string; label: string }[];
}) {
  const [prefix, setPrefix] = useState(""),
    [search, setSearch] = useState("");
  const page = usePage<T>(
    queryPath(path, { [prefixParam]: search, ...filters }),
  );
  const [selected, setSelected] = useState<{
    value: string;
    label: string;
  } | null>(null);
  const options = toOptions(page.items);
  if (
    selected &&
    selected.value === value &&
    !options.some((item) => item.value === value)
  )
    options.unshift(selected);
  return (
    <SpaceBetween size="s">
      <div className="filter-grid">
        <Field
          label={prefixLabel}
          value={prefix}
          onChange={setPrefix}
          description="Literal starts-with search across all matching resources."
        />
        <Button
          onClick={() => {
            setSearch(prefix);
            if (prefix === search) page.reload();
          }}
          disabled={page.loading}
        >
          Search {noun}
        </Button>
      </div>
      <Failure error={page.error} onRetry={page.reload} />
      <Choice
        label={label}
        value={value}
        options={options}
        onChange={(id) => {
          setSelected(options.find((item) => item.value === id) || null);
          onChange(id);
        }}
      />
      {page.loading && <span role="status">Loading {noun}…</span>}
      {!page.loading && !page.items.length && <p>No matching {noun}.</p>}
      <div role="group" aria-label={label + " pages"}>
        {page.pagination}
      </div>
    </SpaceBetween>
  );
}
// With singleAttempt, the action runs at most once whatever its outcome; any
// further attempt, including after an unknown outcome, needs a new
// confirmation.
export function ConfirmAction({
  title,
  children,
  action,
  close,
  done,
  singleAttempt = false,
  size,
}: {
  title: string;
  children: ReactNode;
  action: () => Promise<void>;
  close: () => void;
  done?: () => void;
  singleAttempt?: boolean;
  size?: ModalProps.Size;
}) {
  const [busy, setBusy] = useState(false),
    [error, setError] = useState(""),
    [attempted, setAttempted] = useState(false);
  const pending = useRef(false);
  async function submit() {
    if (busy || pending.current || (singleAttempt && attempted)) return;
    pending.current = true;
    setAttempted(true);
    setBusy(true);
    setError("");
    try {
      await action();
      done?.();
    } catch (error) {
      setError(managementError(error));
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return (
    <Modal
      visible
      size={size}
      header={title}
      closeAriaLabel={"Close " + title.toLowerCase()}
      onDismiss={() => {
        if (!busy) close();
      }}
      footer={
        <SpaceBetween direction="horizontal" size="xs">
          <Button disabled={busy} onClick={close}>
            Cancel
          </Button>
          <Button
            variant="primary"
            loading={busy}
            disabled={singleAttempt && attempted}
            onClick={submit}
          >
            {title}
          </Button>
        </SpaceBetween>
      }
    >
      <SpaceBetween size="m">
        <Alert type="warning">{children}</Alert>
        <Failure error={error} />
      </SpaceBetween>
    </Modal>
  );
}
