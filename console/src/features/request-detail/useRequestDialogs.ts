import { useRef, useState } from "react";

import type { RequestSummary } from "@/domain/request";

export type DialogKind =
  "approve" | "reject" | "retry" | "cancel" | "sendBack" | "resumeRound" | "resumeScratch";

interface ActiveDialog {
  readonly kind: DialogKind;
  /**
   * The request exactly as the page showed it when the operator pressed the
   * button. Request changes and Send back work from this record and name its
   * stage, whatever arrives while the name prompt or the dialog is up.
   */
  readonly record: RequestSummary;
}

export interface RequestDialogs {
  readonly active: ActiveDialog | null;
  /** A dialog is open: every other action waits. */
  readonly acting: boolean;
  readonly open: (kind: Exclude<DialogKind, "approve">) => void;
  /** spec_review / plan_review approval. */
  readonly openApprove: () => void;
  readonly onOpenChange: (open: boolean) => void;
  readonly onDone: () => void;
}

/** Which approval flow dialog is open. */
export function useRequestDialogs(request: RequestSummary): RequestDialogs {
  const [active, setActive] = useState<ActiveDialog | null>(null);
  const finished = useRef(false);

  function openApprove() {
    finished.current = false;
    setActive({ kind: "approve", record: request });
  }

  return {
    active,
    acting: active !== null,
    open: (kind) => {
      finished.current = false;
      setActive({ kind, record: request });
    },
    openApprove,
    onOpenChange: (open) => {
      if (open) return;
      setActive(null);
    },
    onDone: () => {
      finished.current = true;
    },
  };
}
