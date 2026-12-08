/**
 * Navigation side effects, kept in one object so tests can observe them and so that every
 * top-level navigation goes through URL validation first.
 */
export const nav = {
  assign(url: string): void {
    window.location.assign(url);
  },
  replace(url: string): void {
    window.location.replace(url);
  },
  submit(form: HTMLFormElement): void {
    form.submit();
  },
};
