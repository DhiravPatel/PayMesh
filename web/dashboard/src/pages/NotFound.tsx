import { Link } from 'react-router-dom';
import { EmptyState } from '../components/States';

export default function NotFound() {
  return (
    <EmptyState title="Page not found" action={<Link to="/">Go to Home</Link>}>
      The page you are looking for does not exist in the dashboard.
    </EmptyState>
  );
}
