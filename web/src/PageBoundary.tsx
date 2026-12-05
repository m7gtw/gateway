import { Component, type ReactNode } from "react";

// PageBoundary keeps one failing page from blanking the whole console: the
// navigation stays usable and the error is shown in place of the page.
export class PageBoundary extends Component<
  { page: string; children: ReactNode },
  { failed: string | null }
> {
  state = { failed: null as string | null };
  static getDerivedStateFromError(error: Error) {
    return { failed: error.message || "Unexpected error" };
  }
  componentDidUpdate(previous: { page: string }) {
    if (previous.page !== this.props.page && this.state.failed)
      this.setState({ failed: null });
  }
  render() {
    if (this.state.failed)
      return (
        <div className="identity-message" role="alert">
          This page failed to render ({this.state.failed}). Choose another page
          or reload.
        </div>
      );
    return this.props.children;
  }
}
