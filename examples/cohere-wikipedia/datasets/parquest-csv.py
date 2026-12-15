import pandas as pd

# Load the parquet file
df = pd.read_parquet('0000.parquet')

# Export to CSV
df.to_csv('0000.csv', index=False)
