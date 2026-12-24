import { useState } from 'react';
import { ErrorState } from '@/shared/components/ui/ErrorState';
import { getErrorMessage } from '@/lib/errors';
import { useGitHubContributors, type GitHubContributor } from '@/hooks/useGitHubContributors';

const contributionLabel = (count: number) =>
    count === 1 ? '1 contribution' : `${count.toLocaleString()} contributions`;

export const GitHubContributorsSection = () => {
    const { data, isPending, isError, error, refetch } = useGitHubContributors();

    return (
        <section className="pt-8 border-t border-gray-100 space-y-6" aria-labelledby="github-contributors-heading">
            <div className="space-y-2 text-center md:text-left">
                <h2 id="github-contributors-heading" className="text-2xl font-bold text-gray-900">
                    GitHub Contributors
                </h2>
                <p className="text-gray-600 max-w-2xl">
                    Recognizing the people who help build and improve GIKI Wallet.
                </p>
            </div>

            {isPending && (
                <div className="flex items-center justify-center gap-2 py-10 text-gray-500" role="status">
                    <span className="h-5 w-5 animate-spin rounded-full border-b-2 border-primary" aria-hidden />
                    <span>Loading contributors...</span>
                </div>
            )}

            {!isPending && isError && (
                <ErrorState
                    message={getErrorMessage(error)}
                    onRetry={() => {
                        void refetch();
                    }}
                />
            )}

            {!isPending && !isError && data?.length === 0 && (
                <p className="text-center py-10 text-gray-500">
                    No GitHub contributors to show yet.
                </p>
            )}

            {!isPending && !isError && data && data.length > 0 && (
                <ul className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4 list-none p-0 m-0">
                    {data.map((contributor) => (
                        <li key={contributor.login}>
                            <ContributorCard contributor={contributor} />
                        </li>
                    ))}
                </ul>
            )}
        </section>
    );
};

const ContributorCard = ({ contributor }: { contributor: GitHubContributor }) => {
    const [avatarFailed, setAvatarFailed] = useState(false);

    return (
        <a
            href={contributor.html_url}
            target="_blank"
            rel="noopener noreferrer"
            className="flex items-center gap-4 p-4 rounded-xl border border-gray-100 bg-white shadow-sm hover:border-primary/30 hover:shadow-md transition-all duration-200 group"
        >
            {avatarFailed ? (
                <span
                    className="flex h-14 w-14 shrink-0 items-center justify-center rounded-full bg-gray-100 text-sm font-semibold text-gray-500"
                    aria-hidden
                >
                    {contributor.login.slice(0, 1).toUpperCase()}
                </span>
            ) : (
                <img
                    src={contributor.avatar_url}
                    alt={`${contributor.login}'s GitHub avatar`}
                    width={56}
                    height={56}
                    className="h-14 w-14 shrink-0 rounded-full object-cover ring-2 ring-transparent group-hover:ring-primary/20 transition-all"
                    loading="lazy"
                    onError={() => {
                        setAvatarFailed(true);
                    }}
                />
            )}
            <div className="min-w-0 text-left space-y-0.5">
                <p className="truncate font-semibold text-gray-900 group-hover:text-primary transition-colors">
                    {contributor.login}
                </p>
                <p className="text-sm text-gray-500">{contributionLabel(contributor.contributions)}</p>
            </div>
        </a>
    );
};
