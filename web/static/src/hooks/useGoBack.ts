import { useNavigate, useLocation } from 'react-router-dom';

export function useGoBack(fallbackPath: string) {
  const navigate = useNavigate();
  const location = useLocation();

  return () => {
    if (location.key !== 'default') {
      navigate(-1);
    } else {
      navigate(fallbackPath);
    }
  };
}
