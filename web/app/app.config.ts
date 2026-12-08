export default defineAppConfig({
  ui: {
    colors: { primary: 'blue', neutral: 'slate' },
    card: {
      slots: {
        root: 'rounded-xl shadow-[0_1px_3px_0_rgba(15,23,42,0.03),0_8px_24px_-18px_rgba(15,23,42,0.2)] ring-1 ring-slate-200/80 bg-white dark:bg-slate-900',
        header: 'px-5 py-4 sm:px-6 sm:py-5 border-b border-slate-100 dark:border-slate-800',
        body: 'p-5 sm:p-6',
        footer: 'px-5 py-4 sm:px-6 border-t border-slate-100 dark:border-slate-800',
      },
    },
    button: {
      slots: {
        base: 'rounded-lg font-medium transition-[background-color,color,box-shadow] duration-150 cursor-pointer',
      },
      variants: {
        size: {
          sm: { base: 'min-h-8 px-3 text-xs' },
          md: { base: 'min-h-9 px-3.5 text-sm' },
          lg: { base: 'min-h-11 px-4 text-sm' },
        },
        variant: {
          solid: { base: 'shadow-[0_1px_2px_0_rgba(15,23,42,0.08)]' },
          outline: { base: 'shadow-[0_1px_2px_0_rgba(15,23,42,0.025)]' },
        },
      },
    },
    input: {
      slots: {
        base: 'rounded-lg text-sm shadow-[0_1px_2px_0_rgba(15,23,42,0.025)]',
      },
    },
    select: {
      slots: {
        base: 'rounded-lg text-sm shadow-[0_1px_2px_0_rgba(15,23,42,0.025)]',
      },
    },
    modal: {
      slots: {
        content: 'rounded-2xl shadow-[0_20px_70px_-20px_rgba(15,23,42,0.22)]',
        header: 'px-6 py-5',
        body: 'p-6',
        footer: 'justify-end gap-2 px-6 py-4',
        title: 'text-lg font-semibold tracking-tight',
      },
    },
  },
})
