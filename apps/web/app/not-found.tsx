import Link from 'next/link';

/** Next's own is white, and brings a stylesheet that our policy refuses. */
export default function NotFound() {
  return (
    <main id="main" tabIndex={-1} className="grid min-h-dvh place-content-center justify-items-center gap-3 bg-base px-4 text-center text-primary">
      <title>There is nothing here · Earshot</title>
      <h1 className="text-[22px] font-semibold tracking-tight">There is nothing here</h1>
      <Link href="/listen" className="text-[12.5px] text-accent underline">
        To the catalogue
      </Link>
    </main>
  );
}
