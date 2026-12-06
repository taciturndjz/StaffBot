import type { SVGProps } from "react";

type P = SVGProps<SVGSVGElement> & { size?: number };

function I({ size = 16, children, ...rest }: P & { children: React.ReactNode }) {
  return (
    <svg
      viewBox="0 0 20 20"
      width={size}
      height={size}
      fill="none"
      stroke="currentColor"
      strokeWidth={1.6}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      {...rest}
    >
      {children}
    </svg>
  );
}

/* brand mark: a quiet conversation surface (outline only, graphite ink) */
export function Mark({ size = 18, ...rest }: P) {
  return (
    <svg viewBox="0 0 20 20" width={size} height={size} fill="none" stroke="currentColor"
      strokeWidth={1.5} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" {...rest}>
      <path d="M3.4 6.4c0-1.3 1-2.3 2.3-2.3h8.6c1.3 0 2.3 1 2.3 2.3v5.4c0 1.3-1 2.3-2.3 2.3H9.2l-3.6 2.9v-2.9h-.1c-1.2 0-2.1-1-2.1-2.3z" />
      <path d="M6.9 8.3h6.2M6.9 10.9h3.6" />
    </svg>
  );
}

export const Plaza = (p: P) => (
  <I {...p}><rect x="3" y="3" width="6" height="6" rx="1.6" /><rect x="11" y="3" width="6" height="6" rx="1.6" /><rect x="3" y="11" width="6" height="6" rx="1.6" /><path d="M14 11.5v5M11.5 14h5" /></I>
);
export const Mine = (p: P) => (
  <I {...p}><path d="M5 3.5h8.5L17 7v9.5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1v-12a1 1 0 0 1 1-1z" /><path d="M7.5 10h5M7.5 13h3.5" /></I>
);
export const Plus = (p: P) => (<I {...p}><path d="M10 4v12M4 10h12" /></I>);
export const Check = (p: P) => (<I {...p}><path d="M4 10.5 8 15l8-9.5" /></I>);
export const X = (p: P) => (<I {...p}><path d="M5 5l10 10M15 5L5 15" /></I>);
export const Search = (p: P) => (<I {...p}><circle cx="9" cy="9" r="4.6" /><path d="m12.6 12.6 3.9 3.9" /></I>);
export const ChevronRight = (p: P) => (<I {...p}><path d="M8 4.5 13.5 10 8 15.5" /></I>);
export const ChevronDown = (p: P) => (<I {...p}><path d="M4.5 8 10 13.5 15.5 8" /></I>);
export const ArrowLeft = (p: P) => (<I {...p}><path d="M15 10H5M9.5 5 4.5 10l5 5" /></I>);
export const Pencil = (p: P) => (
  <I {...p}><path d="m4 16 1-4 8.6-8.6a1.7 1.7 0 0 1 2.4 0l.6.6a1.7 1.7 0 0 1 0 2.4L8 15z" /><path d="m12.6 5.4 2 2" /></I>
);
export const More = (p: P) => (
  <I {...p} strokeWidth={2}>
    <circle cx="4.5" cy="10" r=".9" fill="currentColor" /><circle cx="10" cy="10" r=".9" fill="currentColor" /><circle cx="15.5" cy="10" r=".9" fill="currentColor" />
  </I>
);
export const Approve = (p: P) => (
  <I {...p}><path d="M10 2.6 16 4.6v4.6c0 3.6-2.4 6.6-6 8.1-3.6-1.5-6-4.5-6-8.1V4.6z" /><path d="M7.4 9.8 9.4 12l3.4-4" /></I>
);
export const Globe = (p: P) => (
  <I {...p}><circle cx="10" cy="10" r="7" /><path d="M3.2 8h13.6M3.2 12h13.6" /><path d="M10 3c-4.2 4.6-4.2 9.4 0 14 4.2-4.6 4.2-9.4 0-14z" /></I>
);
export const Users = (p: P) => (
  <I {...p}><circle cx="7.5" cy="7" r="2.8" /><path d="M3 16c0-2.5 2-4.2 4.5-4.2S12 13.5 12 16" /><path d="M13.2 5.2a2.6 2.6 0 0 1 0 5M14 11.9c2 .3 3.3 1.9 3.3 4.1" /></I>
);
export const Plug = (p: P) => (
  <I {...p}><path d="M7 3v4M13 3v4" /><path d="M5.5 7h9v3.2a4.5 4.5 0 0 1-9 0z" /><path d="M10 14.7V17" /></I>
);
export const Ledger = (p: P) => (
  <I {...p}><rect x="3.5" y="3" width="13" height="14" rx="2" /><path d="M6.8 7h6.4M6.8 10.2h6.4M6.8 13.4h3.6" /></I>
);
export const Eye = (p: P) => (
  <I {...p}><path d="M2.2 10S5 5.2 10 5.2 17.8 10 17.8 10 15 14.8 10 14.8 2.2 10 2.2 10z" /><circle cx="10" cy="10" r="2.4" /></I>
);
export const EyeOff = (p: P) => (
  <I {...p}><path d="M4.2 5.6C2.9 7 2.2 8.4 2.2 8.4s2.8 4.8 7.8 4.8c1.4 0 2.6-.4 3.7-1M16.4 12.2c.9-1 1.4-2.2 1.4-2.2s-2.8-4.8-7.8-4.8" /><path d="M3 3l14 14" /></I>
);
export const Copy = (p: P) => (
  <I {...p}><rect x="6.5" y="6.5" width="9.5" height="9.5" rx="1.8" /><path d="M13.5 6V5.2a1.7 1.7 0 0 0-1.7-1.7H5.2a1.7 1.7 0 0 0-1.7 1.7v6.6c0 .9.7 1.7 1.7 1.7H6" /></I>
);
export const Trash = (p: P) => (
  <I {...p}><path d="M4 6h12M8 6V4.4c0-.5.4-.9.9-.9h2.2c.5 0 .9.4.9.9V6M6 6l.7 10c0 .6.5 1 1.1 1h4.4c.6 0 1-.4 1.1-1L14 6" /></I>
);
export const Send = (p: P) => (<I {...p}><path d="M3.2 10 16.6 4.2 11.6 17l-1.9-5.2z" /><path d="m9.7 11.8 6.9-7.6" /></I>);
export const Play = (p: P) => (<I {...p}><path d="M6.5 4.4 15.5 10l-9 5.6z" /></I>);
export const Key = (p: P) => (
  <I {...p}><circle cx="6.8" cy="11.2" r="3.4" /><path d="m9.4 8.8 6-6M13.4 4.8l2 2M15.8 2.4l2 2" /></I>
);
export const Doc = (p: P) => (
  <I {...p}>
    <path d="M5 2.8h6.2L15 6.6v10.6H5z" />
    <path d="M11 2.9v3.8h3.9M7.4 10.4h5.2M7.4 13.2h5.2" />
  </I>
);

export const Clock = (p: P) => (<I {...p}><circle cx="10" cy="10" r="7" /><path d="M10 5.8V10l3 1.8" /></I>);
export const Bolt = (p: P) => (<I {...p}><path d="M11 2.8 5.5 11h4l-1 6.2L15 8.6h-4z" /></I>);

export const Star = ({ filled, ...p }: P & { filled?: boolean }) => (
  <I {...p}>
    <path d="M10 2.8l2.3 4.7 5.2.7-3.8 3.6.9 5.1-4.6-2.5-4.6 2.5.9-5.1L2.5 8.2l5.2-.7z"
      fill={filled ? "currentColor" : "none"} />
  </I>
);
export const ArrowUp = (p: P) => (<I {...p}><path d="M10 16V5M5.5 9.5 10 5l4.5 4.5" /></I>);
export const ArrowDown = (p: P) => (<I {...p}><path d="M10 4v11M5.5 10.5 10 15l4.5-4.5" /></I>);
export const Switch2 = (p: P) => (<I {...p}><path d="M4 7h9l-2.5-2.5M16 13H7l2.5 2.5" /></I>);

export const Alert = (p: P) => (
  <I {...p}><circle cx="10" cy="10" r="7" /><path d="M10 6.4v4.4M10 13.4v.2" /></I>
);

export const Shield = (p: P) => (
  <I {...p}><path d="M10 3.2 4.6 5.4v4.3c0 3.2 2.2 6 5.4 7.1 3.2-1.1 5.4-3.9 5.4-7.1V5.4z" /><path d="M7.6 9.7l1.7 1.7 3.1-3.2" /></I>
);
export const Zap = (p: P) => (
  <I {...p}><path d="M11.2 2.8 4.9 11h4.2l-.4 6.2L15.4 9h-4.2z" /></I>
);
export const Lock = (p: P) => (
  <I {...p}><rect x="4.6" y="8.6" width="10.8" height="7.4" rx="1.8" /><path d="M7.3 8.6V6.9a2.7 2.7 0 0 1 5.4 0v1.7" /></I>
);

/** 回形针（上传附件） */
export const Paperclip = ({ size = 16 }: { size?: number }) => (
  <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"
    strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M21 12.5 12.5 21a5 5 0 0 1-7-7l8-8a3.5 3.5 0 0 1 5 5l-8 8a2 2 0 0 1-3-3l7-7" />
  </svg>
);

/** 文件夹（本地目录挂载） */
export const Folder = ({ size = 16 }: { size?: number }) => (
  <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8"
    strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z" />
  </svg>
);
